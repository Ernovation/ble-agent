package controller

import (
	"encoding/json"
	"fmt"

	"github.com/Ernovation/ble-agent/internal/protocol"
)

// marshalEnvelope serialises an Envelope to JSON bytes.
func marshalEnvelope(env *protocol.Envelope) ([]byte, error) {
	data, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("marshal envelope: %w", err)
	}
	return data, nil
}
