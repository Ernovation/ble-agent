#!/bin/sh
# Stop any ongoing BLE discovery on the router

# Method 1: Use bluetoothctl (if available)
if command -v bluetoothctl >/dev/null 2>&1; then
    echo "Stopping discovery via bluetoothctl..."
    echo -e "power off\npower on\nquit" | bluetoothctl
    exit 0
fi

# Method 2: Restart bluetoothd
echo "Restarting bluetoothd..."
killall bluetoothd
sleep 1
bluetoothd &
sleep 1
hciconfig hci0 up
