package service

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"rui/internal/domain"
	"rui/internal/identity"
)

type EntryVersion struct {
	Entry                                  domain.Entry
	Revision, RuleSequence, ExclusionEpoch int64
	Deleted                                bool
	Epoch                                  string
}
type CategoryVersion struct {
	Category domain.Category
	Revision int64
	Epoch    string
}
type OccurrenceVersion struct {
	Entry    EntryVersion
	Month    domain.Month
	State    domain.OccurrenceState
	Revision int64
	Epoch    string
}

// CommandStore must preserve its previous argument for conditional writes and
// durable idempotency, including after a lost transaction response.
type CommandStore interface {
	Epoch(context.Context, identity.Principal) (string, error)
	GetEntry(context.Context, identity.Principal, string) (EntryVersion, error)
	SaveEntry(context.Context, identity.Principal, string, *EntryVersion, domain.Entry, string) (EntryVersion, error)
	DeleteEntry(context.Context, identity.Principal, EntryVersion, string) (EntryVersion, error)
	GetCategory(context.Context, identity.Principal, string) (CategoryVersion, error)
	SaveCategory(context.Context, identity.Principal, string, *CategoryVersion, domain.Category, string) (CategoryVersion, error)
	ArchiveCategory(context.Context, identity.Principal, CategoryVersion, string) (CategoryVersion, error)
	GetOccurrence(context.Context, identity.Principal, string, domain.Month) (OccurrenceVersion, error)
	ChangeOccurrence(context.Context, identity.Principal, OccurrenceVersion, string, string) (OccurrenceVersion, error)
}

type Commands struct {
	store CommandStore
	keys  [][]byte
}

func NewCommands(store CommandStore, key []byte, previousKeys ...[]byte) (*Commands, error) {
	if store == nil || len(key) < 32 {
		return nil, errors.New("command store and key of at least 32 bytes required")
	}
	previous, err := copyPreviousKeys(previousKeys)
	if err != nil {
		return nil, err
	}
	return &Commands{store: store, keys: append([][]byte{append([]byte(nil), key...)}, previous...)}, nil
}

type commandToken struct {
	Owner string          `json:"o"`
	Kind  string          `json:"k"`
	ID    string          `json:"i"`
	Month domain.Month    `json:"m,omitempty"`
	Value json.RawMessage `json:"v"`
}

func tokenCipher(key []byte) (cipher.AEAD, error) {
	derived := sha256.Sum256(append([]byte("rui-command-revisions-v1:"), key...))
	block, err := aes.NewCipher(derived[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (c *Commands) seal(p identity.Principal, kind, id string, month domain.Month, value any) (string, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	plain, err := json.Marshal(commandToken{ownerID(p), kind, id, month, b})
	if err != nil {
		return "", err
	}
	aead, err := tokenCipher(c.keys[0])
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, plain, []byte("rui-command-v1"))), nil
}

func (c *Commands) open(token string, p identity.Principal, kind, id string, month domain.Month, result any) error {
	if !p.Valid() {
		return ErrUnauthorized
	}
	if len(token) == 0 || len(token) > 8192 {
		return domain.ErrInvalid
	}
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return domain.ErrInvalid
	}
	for _, key := range c.keys {
		aead, err := tokenCipher(key)
		if err != nil || len(b) < aead.NonceSize()+aead.Overhead() {
			continue
		}
		plain, err := aead.Open(nil, b[:aead.NonceSize()], b[aead.NonceSize():], []byte("rui-command-v1"))
		if err != nil {
			continue
		}
		var data commandToken
		if json.Unmarshal(plain, &data) != nil || data.Owner != ownerID(p) || data.Kind != kind || data.ID != id || data.Month != month || json.Unmarshal(data.Value, result) != nil {
			return domain.ErrInvalid
		}
		return nil
	}
	return domain.ErrInvalid
}

func validOp(op string) bool { return len(op) > 0 && len(op) <= 128 && strings.TrimSpace(op) == op }

// IDs are stable for the same owner, type and operation key, including after
// key rotation and an unknown outcome. IDs are not an authorization boundary.
func generatedID(p identity.Principal, kind, op string) string {
	b, _ := json.Marshal([]string{p.Issuer, p.Subject, kind, op})
	hash := sha256.Sum256(b)
	return hex.EncodeToString(hash[:16])
}

type WriteContext struct {
	Revision string `json:"revision"`
}

func (c *Commands) Context(ctx context.Context, p identity.Principal) (WriteContext, error) {
	if !p.Valid() {
		return WriteContext{}, ErrUnauthorized
	}
	epoch, err := c.store.Epoch(ctx, p)
	if err != nil {
		return WriteContext{}, err
	}
	if epoch == "" {
		return WriteContext{}, errors.New("missing epoch")
	}
	token, err := c.seal(p, "create", "", "", epoch)
	return WriteContext{token}, err
}

type EntryResource struct {
	Revision string       `json:"revision"`
	Entry    domain.Entry `json:"entry"`
}
type CategoryResource struct {
	Revision string          `json:"revision"`
	Category domain.Category `json:"category"`
}
type OccurrenceResource struct {
	Revision string `json:"revision"`
}

func (c *Commands) entryResponse(p identity.Principal, v EntryVersion) (EntryResource, error) {
	token, err := c.seal(p, "entry", v.Entry.ID, "", v)
	return EntryResource{token, v.Entry}, err
}
func (c *Commands) categoryResponse(p identity.Principal, v CategoryVersion) (CategoryResource, error) {
	token, err := c.seal(p, "category", v.Category.ID, "", v)
	return CategoryResource{token, v.Category}, err
}
func (c *Commands) Entry(ctx context.Context, p identity.Principal, id string) (EntryResource, error) {
	if !p.Valid() {
		return EntryResource{}, ErrUnauthorized
	}
	if id == "" {
		return EntryResource{}, domain.ErrInvalid
	}
	v, err := c.store.GetEntry(ctx, p, id)
	if err != nil {
		return EntryResource{}, err
	}
	return c.entryResponse(p, v)
}
func (c *Commands) Category(ctx context.Context, p identity.Principal, id string) (CategoryResource, error) {
	if !p.Valid() {
		return CategoryResource{}, ErrUnauthorized
	}
	if id == "" {
		return CategoryResource{}, domain.ErrInvalid
	}
	v, err := c.store.GetCategory(ctx, p, id)
	if err != nil {
		return CategoryResource{}, err
	}
	return c.categoryResponse(p, v)
}
func (c *Commands) Occurrence(ctx context.Context, p identity.Principal, id string, month domain.Month) (OccurrenceResource, error) {
	if !p.Valid() {
		return OccurrenceResource{}, ErrUnauthorized
	}
	if id == "" || !month.Valid() {
		return OccurrenceResource{}, domain.ErrInvalid
	}
	v, err := c.store.GetOccurrence(ctx, p, id, month)
	if err != nil {
		return OccurrenceResource{}, err
	}
	token, err := c.seal(p, "occurrence", id, month, v)
	return OccurrenceResource{token}, err
}

func (c *Commands) CreateEntry(ctx context.Context, p identity.Principal, token, op string, value domain.Entry) (EntryResource, error) {
	if !validOp(op) {
		return EntryResource{}, domain.ErrInvalid
	}
	var epoch string
	if err := c.open(token, p, "create", "", "", &epoch); err != nil {
		return EntryResource{}, err
	}
	value.ID = generatedID(p, "entry", op)
	v, err := c.store.SaveEntry(ctx, p, epoch, nil, value, op)
	if err != nil {
		return EntryResource{}, err
	}
	return c.entryResponse(p, v)
}
func (c *Commands) UpdateEntry(ctx context.Context, p identity.Principal, id, token, op string, value domain.Entry) (EntryResource, error) {
	if !validOp(op) || id == "" {
		return EntryResource{}, domain.ErrInvalid
	}
	var previous EntryVersion
	if err := c.open(token, p, "entry", id, "", &previous); err != nil {
		return EntryResource{}, err
	}
	value.ID = id
	v, err := c.store.SaveEntry(ctx, p, previous.Epoch, &previous, value, op)
	if err != nil {
		return EntryResource{}, err
	}
	return c.entryResponse(p, v)
}
func (c *Commands) DeleteEntry(ctx context.Context, p identity.Principal, id, token, op string) error {
	if !validOp(op) || id == "" {
		return domain.ErrInvalid
	}
	var previous EntryVersion
	if err := c.open(token, p, "entry", id, "", &previous); err != nil {
		return err
	}
	_, err := c.store.DeleteEntry(ctx, p, previous, op)
	return err
}
func (c *Commands) CreateCategory(ctx context.Context, p identity.Principal, token, op string, value domain.Category) (CategoryResource, error) {
	if !validOp(op) {
		return CategoryResource{}, domain.ErrInvalid
	}
	var epoch string
	if err := c.open(token, p, "create", "", "", &epoch); err != nil {
		return CategoryResource{}, err
	}
	value.ID = generatedID(p, "category", op)
	v, err := c.store.SaveCategory(ctx, p, epoch, nil, value, op)
	if err != nil {
		return CategoryResource{}, err
	}
	return c.categoryResponse(p, v)
}
func (c *Commands) UpdateCategory(ctx context.Context, p identity.Principal, id, token, op string, value domain.Category) (CategoryResource, error) {
	if !validOp(op) || id == "" {
		return CategoryResource{}, domain.ErrInvalid
	}
	var previous CategoryVersion
	if err := c.open(token, p, "category", id, "", &previous); err != nil {
		return CategoryResource{}, err
	}
	value.ID = id
	v, err := c.store.SaveCategory(ctx, p, previous.Epoch, &previous, value, op)
	if err != nil {
		return CategoryResource{}, err
	}
	return c.categoryResponse(p, v)
}
func (c *Commands) ArchiveCategory(ctx context.Context, p identity.Principal, id, token, op string) error {
	if !validOp(op) || id == "" {
		return domain.ErrInvalid
	}
	var previous CategoryVersion
	if err := c.open(token, p, "category", id, "", &previous); err != nil {
		return err
	}
	_, err := c.store.ArchiveCategory(ctx, p, previous, op)
	return err
}
func (c *Commands) ChangeOccurrence(ctx context.Context, p identity.Principal, id string, month domain.Month, token, op, action string) error {
	if !validOp(op) || id == "" || !month.Valid() || (action != "mark" && action != "unmark" && action != "exclude") {
		return domain.ErrInvalid
	}
	var previous OccurrenceVersion
	if err := c.open(token, p, "occurrence", id, month, &previous); err != nil {
		return err
	}
	_, err := c.store.ChangeOccurrence(ctx, p, previous, action, op)
	return err
}
