package agent

// Package agent implements the BLE agent that runs on an OpenWrt router or
// Linux host.  It manages a Bluetooth adapter via the BlueZ D-Bus API
// (github.com/muka/go-bluetooth) and exposes every BLE operation as an event
// emitted through a callback so the MQTT layer can forward it to the controller.

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Ernovation/ble-agent/internal/protocol"
	"github.com/godbus/dbus/v5"
	"github.com/muka/go-bluetooth/api"
	"github.com/muka/go-bluetooth/bluez/profile/adapter"
	"github.com/muka/go-bluetooth/bluez/profile/device"
	"github.com/muka/go-bluetooth/bluez/profile/gatt"
	log "github.com/sirupsen/logrus"
)

// BLEEvent is emitted by BLEManager for every asynchronous BLE occurrence.
type BLEEvent struct {
	// Type matches one of the protocol.MsgEvt* constants.
	Type string
	// CorrelID links this event to the command that triggered it.
	CorrelID string
	// Payload is one of the protocol.*Evt structs.
	Payload interface{}
}

// charKey produces a deterministic map key for a characteristic.
func charKey(address, svcUUID, charUUID string) string {
	return fmt.Sprintf("%s|%s|%s", strings.ToUpper(address), strings.ToUpper(svcUUID), strings.ToUpper(charUUID))
}

// deviceCache caches the D-Bus objects for a connected peripheral so that
// read/write/notify do not need to re-traverse the service hierarchy every time.
type deviceCache struct {
	dev   *device.Device1
	svcs  map[string]*gatt.GattService1        // svcUUID (upper) -> service
	chars map[string]*gatt.GattCharacteristic1 // charKey -> characteristic
}

// BLEManager wraps the BlueZ adapter and all connected peripherals.
// All public methods are safe for concurrent use.
type BLEManager struct {
	adapterID string
	adapter   *adapter.Adapter1

	mu         sync.RWMutex
	devCache   map[string]*deviceCache       // upper MAC -> cache
	notifyCtxs map[string]context.CancelFunc // charKey -> cancel

	scanCancel context.CancelFunc

	// eventFn is called from goroutines whenever a BLE event occurs.
	eventFn func(BLEEvent)
}

// NewBLEManager initialises the Bluetooth adapter identified by adapterID
// (e.g. "hci0") and returns a BLEManager ready for use.
func NewBLEManager(adapterID string, eventFn func(BLEEvent)) (*BLEManager, error) {
	a, err := adapter.GetAdapter(adapterID)
	if err != nil {
		return nil, fmt.Errorf("get adapter %q: %w", adapterID, err)
	}
	// Stop any ongoing discovery from previous sessions or other processes.
	if err := a.StopDiscovery(); err != nil {
		if !strings.Contains(err.Error(), "No discovery started") {
			log.WithError(err).Warn("ble: StopDiscovery on init (non-fatal)")
		}
	}
	// Flush stale cached devices so the adapter starts clean.
	if err := a.FlushDevices(); err != nil {
		log.WithError(err).Warn("ble: flush devices (non-fatal)")
	}
	return &BLEManager{
		adapterID:  adapterID,
		adapter:    a,
		devCache:   make(map[string]*deviceCache),
		notifyCtxs: make(map[string]context.CancelFunc),
		eventFn:    eventFn,
	}, nil
}

// AdapterID returns the adapter name (e.g. "hci0").
func (m *BLEManager) AdapterID() string { return m.adapterID }

// Close cancels all ongoing operations and releases resources.
func (m *BLEManager) Close() {
	m.StopScan()
	m.mu.Lock()
	for _, cancel := range m.notifyCtxs {
		cancel()
	}
	m.mu.Unlock()
	api.Exit()
}

// ConnectedDevices returns the MAC addresses of currently connected peripherals.
func (m *BLEManager) ConnectedDevices() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var addrs []string
	for addr, c := range m.devCache {
		if props, err := c.dev.GetProperties(); err == nil && props.Connected {
			addrs = append(addrs, addr)
		}
	}
	return addrs
}

// ─── Scan ────────────────────────────────────────────────────────────────────

// StartScan begins a BLE scan.  Any in-progress scan is stopped first.
// Discovered devices are forwarded through eventFn as ScanResultEvt payloads.
// If duration > 0 the scan stops automatically after that interval.
func (m *BLEManager) StartScan(
	ctx context.Context,
	correlID string,
	filter *protocol.ScanFilter,
	duration time.Duration,
	reportInterval time.Duration,
) error {
	// Cancel any existing scan.
	m.mu.Lock()
	if m.scanCancel != nil {
		m.scanCancel()
		m.scanCancel = nil
	}
	m.mu.Unlock()

	// Ensure discovery is stopped at the adapter level before starting a new scan.
	// This handles cases where discovery is running from a previous session or another process.
	if err := m.adapter.StopDiscovery(); err != nil {
		// Ignore "No discovery started" error - this is expected if nothing was running.
		if !strings.Contains(err.Error(), "No discovery started") {
			log.WithError(err).Warn("ble: StopDiscovery (non-fatal)")
		}
	}
	// Give BlueZ a moment to fully stop discovery.
	time.Sleep(100 * time.Millisecond)

	discFilter := &adapter.DiscoveryFilter{Transport: "le"}
	if filter != nil {
		if filter.MinRSSI != 0 {
			discFilter.RSSI = filter.MinRSSI
		}
		if len(filter.ServiceUUIDs) > 0 {
			discFilter.UUIDs = filter.ServiceUUIDs
		}
	}

	discovery, cancelDisc, err := api.Discover(m.adapter, discFilter)
	if err != nil {
		return fmt.Errorf("start discovery: %w", err)
	}

	scanCtx, scanCancel := context.WithCancel(ctx)
	if duration > 0 {
		scanCtx, scanCancel = context.WithTimeout(ctx, duration)
	}

	m.mu.Lock()
	m.scanCancel = scanCancel
	m.mu.Unlock()

	// Per-address report-interval throttle.
	type seenEntry struct{ t time.Time }
	var (
		seenMu sync.Mutex
		seen   = make(map[string]time.Time)
	)

	go func() {
		defer cancelDisc()
		defer func() {
			m.mu.Lock()
			m.scanCancel = nil
			m.mu.Unlock()
		}()

		for {
			select {
			case <-scanCtx.Done():
				return
			case ev, ok := <-discovery:
				if !ok {
					return
				}
				if ev.Type != adapter.DeviceAdded {
					continue
				}

				dev, err := device.NewDevice1(ev.Path)
				if err != nil {
					log.WithError(err).Debug("ble: NewDevice1")
					continue
				}
				props, err := dev.GetProperties()
				if err != nil {
					log.WithError(err).Debug("ble: GetProperties")
					continue
				}

				// Client-side filter application.
				if filter != nil {
					if filter.NamePrefix != "" &&
						!strings.HasPrefix(props.Name, filter.NamePrefix) {
						continue
					}
					if filter.MinRSSI != 0 && props.RSSI < filter.MinRSSI {
						continue
					}
					if len(filter.Addresses) > 0 && !addressInList(props.Address, filter.Addresses) {
						continue
					}
				}

				// Report-interval throttle.
				if reportInterval > 0 {
					seenMu.Lock()
					last := seen[props.Address]
					if time.Since(last) < reportInterval {
						seenMu.Unlock()
						continue
					}
					seen[props.Address] = time.Now()
					seenMu.Unlock()
				}

				// Cache device for later connect/read/write.
				m.mu.Lock()
				if _, exists := m.devCache[strings.ToUpper(props.Address)]; !exists {
					m.devCache[strings.ToUpper(props.Address)] = &deviceCache{
						dev:   dev,
						svcs:  make(map[string]*gatt.GattService1),
						chars: make(map[string]*gatt.GattCharacteristic1),
					}
				}
				m.mu.Unlock()

				m.eventFn(BLEEvent{
					Type:     string(protocol.MsgEvtScanResult),
					CorrelID: correlID,
					Payload:  buildScanResult(props),
				})
			}
		}
	}()
	return nil
}

// StopScan cancels an in-progress scan.
func (m *BLEManager) StopScan() {
	m.mu.Lock()
	cancel := m.scanCancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// IsScanning reports whether a scan is currently active.
func (m *BLEManager) IsScanning() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.scanCancel != nil
}

// ─── Connect / Disconnect ────────────────────────────────────────────────────

// Connect asynchronously connects to a peripheral.  A ConnectedEvt (or
// ErrorEvt) is emitted through eventFn when the operation completes.
func (m *BLEManager) Connect(ctx context.Context, correlID, address string, timeoutSec int) {
	go func() {
		timeout := time.Duration(timeoutSec) * time.Second
		if timeout == 0 {
			timeout = 15 * time.Second
		}
		ctxT, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		dev, err := m.getOrDiscoverDevice(ctxT, strings.ToUpper(address))
		if err != nil {
			m.emitError(correlID, 1, fmt.Sprintf("find device %s: %v", address, err))
			return
		}

		if err := dev.Connect(); err != nil {
			m.emitError(correlID, 2, fmt.Sprintf("connect %s: %v", address, err))
			return
		}

		if err := waitConnected(ctxT, dev); err != nil {
			m.emitError(correlID, 2, fmt.Sprintf("wait connected %s: %v", address, err))
			return
		}

		m.eventFn(BLEEvent{
			Type:     string(protocol.MsgEvtConnected),
			CorrelID: correlID,
			Payload:  protocol.ConnectedEvt{Address: address},
		})

		// Monitor for remote-initiated disconnection.
		go m.watchDisconnect(dev, address)
	}()
}

// Disconnect asynchronously disconnects from a peripheral.
func (m *BLEManager) Disconnect(correlID, address string) {
	go func() {
		dev, err := m.cachedDevice(address)
		if err != nil {
			m.emitError(correlID, 3, err.Error())
			return
		}
		if err := dev.Disconnect(); err != nil {
			m.emitError(correlID, 3, fmt.Sprintf("disconnect %s: %v", address, err))
			return
		}
		// Evict from cache so it must be re-discovered.
		m.mu.Lock()
		delete(m.devCache, strings.ToUpper(address))
		m.mu.Unlock()

		m.eventFn(BLEEvent{
			Type:     string(protocol.MsgEvtDisconnected),
			CorrelID: correlID,
			Payload:  protocol.DisconnectedEvt{Address: address, Reason: "requested"},
		})
	}()
}

// ─── Discover ────────────────────────────────────────────────────────────────

// Discover asynchronously enumerates GATT services and characteristics.
func (m *BLEManager) Discover(correlID, address string) {
	go func() {
		dev, err := m.cachedDevice(address)
		if err != nil {
			m.emitDiscoverError(correlID, address, err)
			return
		}

		// Wait for BlueZ to resolve services (typically < 2 s after connect).
		resolveCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := waitServicesResolved(resolveCtx, dev); err != nil {
			m.emitDiscoverError(correlID, address, fmt.Errorf("services not resolved: %w", err))
			return
		}

		services, err := enumerateServices(dev)
		if err != nil {
			m.emitDiscoverError(correlID, address, err)
			return
		}

		// Populate cache.
		m.mu.Lock()
		dc := m.devCache[strings.ToUpper(address)]
		if dc == nil {
			dc = &deviceCache{
				dev:   dev,
				svcs:  make(map[string]*gatt.GattService1),
				chars: make(map[string]*gatt.GattCharacteristic1),
			}
			m.devCache[strings.ToUpper(address)] = dc
		}
		for svcUUID, svc := range services.svcObjects {
			dc.svcs[strings.ToUpper(svcUUID)] = svc
		}
		for ck, char := range services.charObjects {
			dc.chars[ck] = char
		}
		m.mu.Unlock()

		m.eventFn(BLEEvent{
			Type:     string(protocol.MsgEvtDiscoverResult),
			CorrelID: correlID,
			Payload:  protocol.DiscoverResultEvt{Address: address, Services: services.proto},
		})
	}()
}

// ─── Read / Write ────────────────────────────────────────────────────────────

// Read asynchronously reads the value of a GATT characteristic.
func (m *BLEManager) Read(correlID, address, svcUUID, charUUID string) {
	go func() {
		char, err := m.getChar(address, svcUUID, charUUID)
		if err != nil {
			m.eventFn(BLEEvent{
				Type:     string(protocol.MsgEvtReadResult),
				CorrelID: correlID,
				Payload:  protocol.ReadResultEvt{Address: address, ServiceUUID: svcUUID, CharUUID: charUUID, Error: err.Error()},
			})
			return
		}
		value, err := char.ReadValue(map[string]interface{}{})
		if err != nil {
			m.eventFn(BLEEvent{
				Type:     string(protocol.MsgEvtReadResult),
				CorrelID: correlID,
				Payload:  protocol.ReadResultEvt{Address: address, ServiceUUID: svcUUID, CharUUID: charUUID, Error: err.Error()},
			})
			return
		}
		m.eventFn(BLEEvent{
			Type:     string(protocol.MsgEvtReadResult),
			CorrelID: correlID,
			Payload:  protocol.ReadResultEvt{Address: address, ServiceUUID: svcUUID, CharUUID: charUUID, Value: value},
		})
	}()
}

// Write asynchronously writes a value to a GATT characteristic.
func (m *BLEManager) Write(correlID, address, svcUUID, charUUID string, value []byte, withResponse bool) {
	go func() {
		char, err := m.getChar(address, svcUUID, charUUID)
		if err != nil {
			m.eventFn(BLEEvent{
				Type:     string(protocol.MsgEvtWriteResult),
				CorrelID: correlID,
				Payload:  protocol.WriteResultEvt{Address: address, ServiceUUID: svcUUID, CharUUID: charUUID, Error: err.Error()},
			})
			return
		}
		opts := map[string]interface{}{}
		if withResponse {
			opts["type"] = "request"
		} else {
			opts["type"] = "command"
		}
		if err := char.WriteValue(value, opts); err != nil {
			m.eventFn(BLEEvent{
				Type:     string(protocol.MsgEvtWriteResult),
				CorrelID: correlID,
				Payload:  protocol.WriteResultEvt{Address: address, ServiceUUID: svcUUID, CharUUID: charUUID, Error: err.Error()},
			})
			return
		}
		m.eventFn(BLEEvent{
			Type:     string(protocol.MsgEvtWriteResult),
			CorrelID: correlID,
			Payload:  protocol.WriteResultEvt{Address: address, ServiceUUID: svcUUID, CharUUID: charUUID},
		})
	}()
}

// ─── Notify ──────────────────────────────────────────────────────────────────

// Subscribe subscribes to notifications from a GATT characteristic.
// NotifyDataEvt events are emitted through eventFn for each notification.
func (m *BLEManager) Subscribe(ctx context.Context, correlID, address, svcUUID, charUUID string) {
	go func() {
		char, err := m.getChar(address, svcUUID, charUUID)
		if err != nil {
			m.emitError(correlID, 5, err.Error())
			return
		}

		ck := charKey(address, svcUUID, charUUID)
		m.mu.Lock()
		if _, already := m.notifyCtxs[ck]; already {
			m.mu.Unlock()
			return // already subscribed; silently ignore
		}
		notifyCtx, notifyCancel := context.WithCancel(ctx)
		m.notifyCtxs[ck] = notifyCancel
		m.mu.Unlock()

		if err := char.StartNotify(); err != nil {
			notifyCancel()
			m.mu.Lock()
			delete(m.notifyCtxs, ck)
			m.mu.Unlock()
			m.emitError(correlID, 5, fmt.Sprintf("StartNotify %s/%s: %v", svcUUID, charUUID, err))
			return
		}

		propCh, err := char.WatchProperties()
		if err != nil {
			notifyCancel()
			m.mu.Lock()
			delete(m.notifyCtxs, ck)
			m.mu.Unlock()
			char.StopNotify() //nolint:errcheck
			m.emitError(correlID, 5, fmt.Sprintf("WatchProperties %s/%s: %v", svcUUID, charUUID, err))
			return
		}

		go func() {
			defer func() {
				char.StopNotify()              //nolint:errcheck
				char.UnwatchProperties(propCh) //nolint:errcheck
				m.mu.Lock()
				delete(m.notifyCtxs, ck)
				m.mu.Unlock()
			}()
			for {
				select {
				case <-notifyCtx.Done():
					return
				case update, ok := <-propCh:
					if !ok {
						return
					}
					if update == nil {
						continue
					}
					// BlueZ signals "Value" property change when a notification arrives.
					if update.Name != "Value" {
						continue
					}
					val, ok := update.Value.([]byte)
					if !ok {
						continue
					}
					m.eventFn(BLEEvent{
						Type: string(protocol.MsgEvtNotifyData),
						Payload: protocol.NotifyDataEvt{
							Address:     address,
							ServiceUUID: svcUUID,
							CharUUID:    charUUID,
							Value:       val,
						},
					})
				}
			}
		}()
	}()
}

// Unsubscribe cancels a notification subscription.
func (m *BLEManager) Unsubscribe(address, svcUUID, charUUID string) {
	ck := charKey(address, svcUUID, charUUID)
	m.mu.Lock()
	cancel, ok := m.notifyCtxs[ck]
	m.mu.Unlock()
	if ok {
		cancel()
	}
}

// ─── Internal helpers ─────────────────────────────────────────────────────────

func (m *BLEManager) cachedDevice(address string) (*device.Device1, error) {
	m.mu.RLock()
	dc, ok := m.devCache[strings.ToUpper(address)]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("device %s not found in cache; scan and connect first", address)
	}
	return dc.dev, nil
}

// getOrDiscoverDevice returns a cached Device1 or performs a short scan to find it.
func (m *BLEManager) getOrDiscoverDevice(ctx context.Context, address string) (*device.Device1, error) {
	m.mu.RLock()
	dc, ok := m.devCache[address]
	m.mu.RUnlock()
	if ok {
		return dc.dev, nil
	}

	log.WithField("address", address).Debug("ble: device not cached, performing discovery")
	disc, cancelDisc, err := api.Discover(m.adapter, &adapter.DiscoveryFilter{Transport: "le"})
	if err != nil {
		return nil, fmt.Errorf("discover: %w", err)
	}
	defer cancelDisc()

	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("device %s not found before timeout: %w", address, ctx.Err())
		case ev, ok := <-disc:
			if !ok {
				return nil, fmt.Errorf("discovery channel closed without finding %s", address)
			}
			d, err := device.NewDevice1(ev.Path)
			if err != nil {
				continue
			}
			props, err := d.GetProperties()
			if err != nil {
				continue
			}
			if strings.ToUpper(props.Address) == address {
				m.mu.Lock()
				m.devCache[address] = &deviceCache{
					dev:   d,
					svcs:  make(map[string]*gatt.GattService1),
					chars: make(map[string]*gatt.GattCharacteristic1),
				}
				m.mu.Unlock()
				return d, nil
			}
		}
	}
}

// getChar returns a cached GattCharacteristic1, performing discovery if needed.
func (m *BLEManager) getChar(address, svcUUID, charUUID string) (*gatt.GattCharacteristic1, error) {
	ck := charKey(address, svcUUID, charUUID)
	m.mu.RLock()
	dc, ok := m.devCache[strings.ToUpper(address)]
	if ok {
		if char, found := dc.chars[strings.ToUpper(charUUID)]; found {
			m.mu.RUnlock()
			return char, nil
		}
	}
	m.mu.RUnlock()

	// Cache miss: run discovery.
	if !ok {
		return nil, fmt.Errorf("device %s not found; connect first", address)
	}

	resolveCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := waitServicesResolved(resolveCtx, dc.dev); err != nil {
		return nil, fmt.Errorf("services not resolved for %s: %w", address, err)
	}

	svcs, err := enumerateServices(dc.dev)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	for k, v := range svcs.svcObjects {
		dc.svcs[strings.ToUpper(k)] = v
	}
	for k, v := range svcs.charObjects {
		dc.chars[k] = v
	}
	m.mu.Unlock()

	m.mu.RLock()
	char, found := dc.chars[strings.ToUpper(ck)]
	m.mu.RUnlock()
	if !found {
		return nil, fmt.Errorf("characteristic %s not found in service %s on %s", charUUID, svcUUID, address)
	}
	return char, nil
}

func (m *BLEManager) watchDisconnect(dev *device.Device1, address string) {
	propCh, err := dev.WatchProperties()
	if err != nil {
		return
	}
	defer dev.UnwatchProperties(propCh) //nolint:errcheck

	for update := range propCh {
		if update == nil {
			continue
		}
		if update.Name == "Connected" {
			if connected, ok := update.Value.(bool); ok && !connected {
				// Evict from cache.
				m.mu.Lock()
				delete(m.devCache, strings.ToUpper(address))
				m.mu.Unlock()

				m.eventFn(BLEEvent{
					Type: string(protocol.MsgEvtDisconnected),
					Payload: protocol.DisconnectedEvt{
						Address: address,
						Reason:  "remote",
					},
				})
				return
			}
		}
	}
}

func (m *BLEManager) emitError(correlID string, code int, msg string) {
	m.eventFn(BLEEvent{
		Type:     string(protocol.MsgEvtError),
		CorrelID: correlID,
		Payload:  protocol.ErrorEvt{Code: code, Message: msg},
	})
}

func (m *BLEManager) emitDiscoverError(correlID, address string, err error) {
	m.eventFn(BLEEvent{
		Type:     string(protocol.MsgEvtDiscoverResult),
		CorrelID: correlID,
		Payload:  protocol.DiscoverResultEvt{Address: address, Error: err.Error()},
	})
}

// ─── GATT helpers ─────────────────────────────────────────────────────────────

type serviceEnum struct {
	proto       []protocol.GATTService
	svcObjects  map[string]*gatt.GattService1
	charObjects map[string]*gatt.GattCharacteristic1 // charKey -> char
}

// enumerateServices walks the GATT hierarchy of a connected device.
func enumerateServices(dev *device.Device1) (*serviceEnum, error) {
	result := &serviceEnum{
		svcObjects:  make(map[string]*gatt.GattService1),
		charObjects: make(map[string]*gatt.GattCharacteristic1),
	}

	devProps, err := dev.GetProperties()
	if err != nil {
		return nil, fmt.Errorf("GetProperties: %w", err)
	}
	devAddr := devProps.Address

	// Get all characteristic paths.
	charPaths, err := dev.GetCharacteristicsList()
	if err != nil {
		return nil, fmt.Errorf("GetCharacteristicsList: %w", err)
	}

	// Build a map of services.
	type svcInfo struct {
		obj   *gatt.GattService1
		uuid  string
		chars []protocol.GATTCharacteristic
	}
	services := make(map[dbus.ObjectPath]*svcInfo)

	for _, charPath := range charPaths {
		char, err := gatt.NewGattCharacteristic1(charPath)
		if err != nil {
			log.WithError(err).Debug("ble: NewGattCharacteristic1")
			continue
		}
		charProps, err := char.GetProperties()
		if err != nil {
			log.WithError(err).Debug("ble: char.GetProperties")
			continue
		}

		// Get or create service info.
		svcPath := charProps.Service
		si, ok := services[svcPath]
		if !ok {
			svc, err := gatt.NewGattService1(svcPath)
			if err != nil {
				log.WithError(err).Debug("ble: NewGattService1")
				continue
			}
			svcProps, err := svc.GetProperties()
			if err != nil {
				log.WithError(err).Debug("ble: svc.GetProperties")
				continue
			}
			si = &svcInfo{
				obj:  svc,
				uuid: svcProps.UUID,
			}
			services[svcPath] = si
			result.svcObjects[strings.ToUpper(svcProps.UUID)] = svc
		}

		// Store the characteristic in our cache.
		ck := charKey(devAddr, si.uuid, charProps.UUID)
		result.charObjects[strings.ToUpper(ck)] = char

		// Get descriptors.
		descPaths, err := char.GetDescriptors()
		if err != nil {
			log.WithError(err).Debug("ble: char.GetDescriptors")
		}
		var descs []protocol.GATTDescriptor
		for _, descPath := range descPaths {
			desc, err := gatt.NewGattDescriptor1(descPath)
			if err != nil {
				continue
			}
			descUUID, err := desc.GetUUID()
			if err != nil {
				continue
			}
			descs = append(descs, protocol.GATTDescriptor{UUID: descUUID})
		}

		si.chars = append(si.chars, protocol.GATTCharacteristic{
			UUID:        charProps.UUID,
			Properties:  charProps.Flags,
			Descriptors: descs,
		})
	}

	// Convert to protocol format.
	for svcPath, si := range services {
		_ = svcPath
		svcProps, _ := si.obj.GetProperties()
		result.proto = append(result.proto, protocol.GATTService{
			UUID:            si.uuid,
			Primary:         svcProps != nil && svcProps.Primary,
			Characteristics: si.chars,
		})
	}

	return result, nil
}

// waitConnected blocks until dev.Connected == true or ctx expires.
func waitConnected(ctx context.Context, dev *device.Device1) error {
	// Fast path: already connected.
	if props, err := dev.GetProperties(); err == nil && props.Connected {
		return nil
	}
	propCh, err := dev.WatchProperties()
	if err != nil {
		// Fall back to polling.
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(200 * time.Millisecond):
				if props, err := dev.GetProperties(); err == nil && props.Connected {
					return nil
				}
			}
		}
	}
	defer dev.UnwatchProperties(propCh) //nolint:errcheck
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case update := <-propCh:
			if update != nil && update.Name == "Connected" {
				if connected, ok := update.Value.(bool); ok && connected {
					return nil
				}
			}
		}
	}
}

// waitServicesResolved blocks until dev.ServicesResolved == true or ctx expires.
func waitServicesResolved(ctx context.Context, dev *device.Device1) error {
	if props, err := dev.GetProperties(); err == nil && props.ServicesResolved {
		return nil
	}
	propCh, err := dev.WatchProperties()
	if err != nil {
		return fmt.Errorf("WatchProperties: %w", err)
	}
	defer dev.UnwatchProperties(propCh) //nolint:errcheck
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("ServicesResolved timeout: %w", ctx.Err())
		case update := <-propCh:
			if update != nil && update.Name == "ServicesResolved" {
				if resolved, ok := update.Value.(bool); ok && resolved {
					return nil
				}
			}
		}
	}
}

// buildScanResult converts BlueZ device properties into a protocol ScanResultEvt.
func buildScanResult(props *device.Device1Properties) protocol.ScanResultEvt {
	r := protocol.ScanResultEvt{
		Address:  props.Address,
		AddrType: props.AddressType,
		Name:     props.Name,
		RSSI:     props.RSSI,
		TxPower:  props.TxPower,
		// Note: BlueZ Device1Properties doesn't expose Connectable field
		ServiceUUIDs: props.UUIDs,
	}
	if len(props.ManufacturerData) > 0 {
		r.ManufacturerData = make(map[uint16]string, len(props.ManufacturerData))
		for cid, data := range props.ManufacturerData {
			// data is interface{}, typically a []byte variant or dbus.Variant
			if b, ok := data.([]byte); ok {
				r.ManufacturerData[cid] = hex.EncodeToString(b)
			}
		}
	}
	if len(props.ServiceData) > 0 {
		r.ServiceData = make(map[string]string, len(props.ServiceData))
		for uuid, data := range props.ServiceData {
			if b, ok := data.([]byte); ok {
				r.ServiceData[uuid] = hex.EncodeToString(b)
			}
		}
	}
	return r
}

func addressInList(addr string, list []string) bool {
	upper := strings.ToUpper(addr)
	for _, a := range list {
		if strings.ToUpper(a) == upper {
			return true
		}
	}
	return false
}
