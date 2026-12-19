package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"rui/internal/domain"
	"rui/internal/identity"
)

var ErrOutcomeUnknown = errors.New("write outcome unknown")

type PeriodVersion struct {
	Epoch     string
	Revision  int64
	IsDefault bool
	Value     domain.Period
}

type PeriodStore interface {
	GetPeriod(context.Context, identity.Principal, domain.Month) (PeriodVersion, error)
	PutPeriod(context.Context, identity.Principal, domain.Month, string, int64, *domain.Period, string) (PeriodVersion, error)
}

type Periods struct {
	store        PeriodStore
	key          []byte
	previousKeys [][]byte
}

func copyPreviousKeys(keys [][]byte) ([][]byte, error) {
	if len(keys) > 4 {
		return nil, errors.New("at most four previous keys are supported")
	}
	result := make([][]byte, 0, len(keys))
	for _, key := range keys {
		if len(key) < 32 {
			return nil, errors.New("previous key must have at least 32 bytes")
		}
		result = append(result, append([]byte(nil), key...))
	}
	return result, nil
}

func NewPeriods(store PeriodStore, key []byte, previousKeys ...[]byte) (*Periods, error) {
	if store == nil || len(key) < 32 {
		return nil, errors.New("period store and key of at least 32 bytes required")
	}
	previous, err := copyPreviousKeys(previousKeys)
	if err != nil {
		return nil, err
	}
	return &Periods{store: store, key: append([]byte(nil), key...), previousKeys: previous}, nil
}

type periodToken struct {
	Owner    string       `json:"o"`
	Month    domain.Month `json:"m"`
	Epoch    string       `json:"e"`
	Revision int64        `json:"v"`
}

func (s *Periods) token(p identity.Principal, month domain.Month, v PeriodVersion) (string, error) {
	if v.Epoch == "" || v.Revision < 0 {
		return "", errors.New("invalid stored version")
	}
	b, err := json.Marshal(periodToken{ownerID(p), month, v.Epoch, v.Revision})
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(b)
	h := hmac.New(sha256.New, s.key)
	_, _ = h.Write([]byte("period:" + payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(h.Sum(nil)), nil
}

func (s *Periods) parse(token string, p identity.Principal, month domain.Month) (periodToken, error) {
	if len(token) > 2048 {
		return periodToken{}, domain.ErrInvalid
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return periodToken{}, domain.ErrInvalid
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return periodToken{}, domain.ErrInvalid
	}
	valid := false
	keys := append([][]byte{s.key}, s.previousKeys...)
	for _, key := range keys {
		h := hmac.New(sha256.New, key)
		_, _ = h.Write([]byte("period:" + parts[0]))
		valid = hmac.Equal(sig, h.Sum(nil)) || valid
	}
	if !valid {
		return periodToken{}, domain.ErrInvalid
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return periodToken{}, domain.ErrInvalid
	}
	var v periodToken
	if json.Unmarshal(data, &v) != nil || v.Owner != ownerID(p) || v.Month != month || v.Epoch == "" || v.Revision < 0 {
		return periodToken{}, domain.ErrInvalid
	}
	return v, nil
}

type PeriodResponse struct {
	Revision  string        `json:"revision"`
	Period    domain.Period `json:"period"`
	IsDefault bool          `json:"isDefault"`
}

func (s *Periods) response(p identity.Principal, month domain.Month, v PeriodVersion) (PeriodResponse, error) {
	value := v.Value
	var err error
	if v.IsDefault {
		value, err = domain.MonthPeriod(month)
	} else if !value.Valid() {
		return PeriodResponse{}, errors.New("invalid stored period")
	}
	if err != nil {
		return PeriodResponse{}, err
	}
	token, err := s.token(p, month, v)
	if err != nil {
		return PeriodResponse{}, err
	}
	return PeriodResponse{token, value, v.IsDefault}, nil
}

func (s *Periods) Get(ctx context.Context, p identity.Principal, month domain.Month) (PeriodResponse, error) {
	if !p.Valid() {
		return PeriodResponse{}, ErrUnauthorized
	}
	if !month.Valid() {
		return PeriodResponse{}, domain.ErrInvalid
	}
	v, err := s.store.GetPeriod(ctx, p, month)
	if err != nil {
		return PeriodResponse{}, err
	}
	return s.response(p, month, v)
}

func (s *Periods) Put(ctx context.Context, p identity.Principal, month domain.Month, expected, opID string, value *domain.Period) (PeriodResponse, error) {
	if !p.Valid() {
		return PeriodResponse{}, ErrUnauthorized
	}
	if !month.Valid() || len(opID) == 0 || len(opID) > 128 || strings.TrimSpace(opID) != opID || (value != nil && !value.Valid()) {
		return PeriodResponse{}, domain.ErrInvalid
	}
	previous, err := s.parse(expected, p, month)
	if err != nil {
		return PeriodResponse{}, err
	}
	v, err := s.store.PutPeriod(ctx, p, month, previous.Epoch, previous.Revision, value, opID)
	if err != nil {
		return PeriodResponse{}, err
	}
	return s.response(p, month, v)
}
