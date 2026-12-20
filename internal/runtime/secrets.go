package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

// CursorKeys caches the current key and retains recently rotated keys so
// cursors and idempotency records issued before rotation remain readable.
// The secret value may be a base64 string or JSON {"current":"...","previous":["..."]}.
type CursorKeys struct {
	client *secretsmanager.Client
	arn    string
	ttl    time.Duration
	mu     sync.Mutex
	loaded time.Time
	keys   [][]byte
}

func NewCursorKeys(client *secretsmanager.Client, arn string) (*CursorKeys, error) {
	if client == nil || strings.TrimSpace(arn) == "" {
		return nil, errors.New("secrets manager client and ARN required")
	}
	return &CursorKeys{client: client, arn: arn, ttl: 5 * time.Minute}, nil
}

func (s *CursorKeys) Load(ctx context.Context) ([][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.keys) > 0 && time.Since(s.loaded) < s.ttl {
		return cloneKeys(s.keys), nil
	}
	out, err := s.client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: &s.arn})
	if err != nil || out.SecretString == nil {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("secret has no SecretString")
	}
	values, err := parseCursorSecret(*out.SecretString)
	if err != nil {
		return nil, err
	}
	s.keys, s.loaded = values, time.Now()
	return cloneKeys(values), nil
}

func parseCursorSecret(value string) ([][]byte, error) {
	value = strings.TrimSpace(value)
	var encoded []string
	if strings.HasPrefix(value, "{") {
		var doc struct {
			Current  string   `json:"current"`
			Previous []string `json:"previous"`
		}
		if err := json.Unmarshal([]byte(value), &doc); err != nil || doc.Current == "" {
			return nil, errors.New("invalid cursor secret JSON")
		}
		encoded = append(encoded, doc.Current)
		encoded = append(encoded, doc.Previous...)
	} else {
		encoded = []string{value}
	}
	if len(encoded) > 5 {
		encoded = encoded[:5]
	}
	keys := make([][]byte, 0, len(encoded))
	seen := map[string]bool{}
	for _, text := range encoded {
		b, err := base64.RawStdEncoding.DecodeString(text)
		if err != nil || len(b) < 32 {
			return nil, errors.New("cursor secret must be base64 with at least 32 bytes")
		}
		id := string(b)
		if !seen[id] {
			seen[id] = true
			keys = append(keys, b)
		}
	}
	if len(keys) == 0 {
		return nil, errors.New("cursor secret is empty")
	}
	return keys, nil
}
func cloneKeys(in [][]byte) [][]byte {
	out := make([][]byte, len(in))
	for i, k := range in {
		out[i] = append([]byte(nil), k...)
	}
	return out
}
