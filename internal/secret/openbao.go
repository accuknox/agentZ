package secret

import (
	"context"
	"encoding/json"
	"fmt"

	baoapi "github.com/openbao/openbao/api/v2"
)

// ReadField loads one JSON-encoded field from an OpenBao KV record.
func ReadField[T any](ctx context.Context, kv *baoapi.KVv2, path, key string) (T, error) {
	var out T

	secret, err := kv.Get(ctx, path)
	if err != nil {
		return out, fmt.Errorf("read openbao secret %q: %w", path, err)
	}
	if secret.Data == nil {
		return out, fmt.Errorf("openbao secret %q is missing data", path)
	}

	raw, ok := secret.Data[key]
	if !ok {
		return out, fmt.Errorf("openbao secret %q is missing key %q", path, key)
	}

	payload, err := fieldPayload(raw)
	if err != nil {
		return out, fmt.Errorf("decode openbao secret %q key %q: %w", path, key, err)
	}
	if err := json.Unmarshal(payload, &out); err != nil {
		return out, fmt.Errorf("unmarshal openbao secret %q key %q: %w", path, key, err)
	}
	return out, nil
}

func fieldPayload(raw any) ([]byte, error) {
	switch value := raw.(type) {
	case string:
		return []byte(value), nil
	case []byte:
		return value, nil
	case map[string]any:
		return json.Marshal(value)
	default:
		return nil, fmt.Errorf("unsupported secret payload type %T", raw)
	}
}
