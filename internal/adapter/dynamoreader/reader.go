// Package dynamoreader adapts consistent DynamoDB snapshots to finance services.
package dynamoreader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"rui/internal/domain"
	"rui/internal/identity"
	"rui/internal/persistence/dynamo"
	"rui/internal/service"
)

type SnapshotReader interface {
	ReadSnapshot(context.Context, identity.Principal, int, int) (*dynamo.Snapshot, error)
}
type RevisionReader interface {
	ReadRevision(context.Context, identity.Principal) (string, int64, error)
}
type Reader struct {
	repo     SnapshotReader
	maxPages int
	maxItems int
}

func New(repo SnapshotReader, maxPages, maxItems int) (*Reader, error) {
	if repo == nil || maxPages <= 0 || maxItems <= 0 {
		return nil, errors.New("repository and positive limits required")
	}
	return &Reader{repo: repo, maxPages: maxPages, maxItems: maxItems}, nil
}

func (r *Reader) ReadView(ctx context.Context, p identity.Principal) (service.View, error) {
	snapshot, err := r.repo.ReadSnapshot(ctx, p, r.maxPages, r.maxItems)
	if errors.Is(err, dynamo.ErrReadChanged) {
		return service.View{}, service.ErrConflict
	}
	if err != nil {
		return service.View{}, err
	}
	data, err := dynamo.ExportV1(snapshot)
	if err != nil {
		return service.View{}, err
	}
	var v struct {
		Version    int                            `json:"version"`
		Entries    []domain.Entry                 `json:"entries"`
		Categories []domain.Category              `json:"categories"`
		Periods    map[domain.Month]domain.Period `json:"periods"`
	}
	if err = json.Unmarshal(data, &v); err != nil || v.Version != 1 {
		return service.View{}, errors.New("invalid materialized view")
	}
	return service.View{Revision: revisionToken(snapshot.Epoch, snapshot.Revision), Entries: v.Entries, Categories: v.Categories, Periods: v.Periods}, nil
}

func revisionToken(epoch string, revision int64) string {
	encoded, _ := json.Marshal(struct {
		Epoch    string
		Revision int64
	}{epoch, revision})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

// ReadRevision avoids loading the entire financial partition on each poll.
func (r *Reader) ReadRevision(ctx context.Context, p identity.Principal) (string, error) {
	repo, ok := r.repo.(RevisionReader)
	if !ok {
		return "", errors.New("repository does not support revision reads")
	}
	epoch, revision, err := repo.ReadRevision(ctx, p)
	if err != nil {
		return "", err
	}
	if epoch == "" || revision < 0 {
		return "", errors.New("invalid account revision")
	}
	return revisionToken(epoch, revision), nil
}

func (r *Reader) CheckActive(ctx context.Context, p identity.Principal) error {
	_, err := r.ReadRevision(ctx, p)
	return err
}
