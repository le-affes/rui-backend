package dynamoreader

import (
	"context"
	"errors"
	"testing"

	"rui/internal/identity"
	"rui/internal/persistence/dynamo"
	"rui/internal/service"
)

type snapshotStub struct {
	snapshot *dynamo.Snapshot
	err      error
}

func (s snapshotStub) ReadSnapshot(context.Context, identity.Principal, int, int) (*dynamo.Snapshot, error) {
	return s.snapshot, s.err
}

func (s snapshotStub) ReadRevision(context.Context, identity.Principal) (string, int64, error) {
	if s.err != nil {
		return "", 0, s.err
	}
	return s.snapshot.Epoch, s.snapshot.Revision, nil
}

func TestReaderMapsSnapshotAndDetectsConcurrentChanges(t *testing.T) {
	p := identity.Principal{Issuer: "i", Subject: "s"}
	reader, _ := New(snapshotStub{snapshot: &dynamo.Snapshot{Epoch: "epoch-a", Revision: 1}}, 3, 100)
	first, err := reader.ReadView(context.Background(), p)
	if err != nil || first.Revision == "" || first.Entries == nil || first.Categories == nil || first.Periods == nil {
		t.Fatalf("%+v %v", first, err)
	}
	gotRevision, err := reader.ReadRevision(context.Background(), p)
	if err != nil || gotRevision != first.Revision {
		t.Fatalf("sync revision differs: %q %v", gotRevision, err)
	}
	reader, _ = New(snapshotStub{snapshot: &dynamo.Snapshot{Epoch: "epoch-b", Revision: 1}}, 3, 100)
	second, err := reader.ReadView(context.Background(), p)
	if err != nil || second.Revision == first.Revision {
		t.Fatal(err)
	}
	reader, _ = New(snapshotStub{err: dynamo.ErrReadChanged}, 3, 100)
	if _, err = reader.ReadView(context.Background(), p); !errors.Is(err, service.ErrConflict) {
		t.Fatal(err)
	}
}
