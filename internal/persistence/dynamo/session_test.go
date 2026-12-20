package dynamo

import (
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"rui/internal/identity"
	"rui/internal/session"
	"testing"
	"time"
)

type sessionInputClient struct {
	update *dynamodb.UpdateItemInput
	err    error
}

func (f *sessionInputClient) GetItem(_ context.Context, _ *dynamodb.GetItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	return &dynamodb.GetItemOutput{}, nil
}
func (f *sessionInputClient) TransactGetItems(_ context.Context, _ *dynamodb.TransactGetItemsInput, opts ...func(*dynamodb.Options)) (*dynamodb.TransactGetItemsOutput, error) {
	return nil, nil
}
func (f *sessionInputClient) Query(_ context.Context, _ *dynamodb.QueryInput, opts ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	return nil, nil
}
func (f *sessionInputClient) TransactWriteItems(_ context.Context, _ *dynamodb.TransactWriteItemsInput, opts ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	return nil, nil
}
func (f *sessionInputClient) PutItem(_ context.Context, _ *dynamodb.PutItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	return nil, nil
}
func (f *sessionInputClient) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.update = in
	if f.err != nil {
		return nil, f.err
	}
	return &dynamodb.UpdateItemOutput{}, nil
}

func TestSessionUpdateExpressionAttributesMatchOperation(t *testing.T) {
	f := &sessionInputClient{}
	repo, _ := New(f, "data", "identity")
	store, _ := NewSessionStore(repo)
	store.now = func() time.Time { return time.Unix(1000, 0) }
	p := identity.Principal{Issuer: "issuer", Subject: "subject"}
	token := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if err := store.Activity(context.Background(), p, token); err != nil {
		t.Fatal(err)
	}
	if got, want := len(f.update.ExpressionAttributeNames), 4; got != want {
		t.Fatalf("activity names=%d want %d", got, want)
	}
	if got, want := len(f.update.ExpressionAttributeValues), 5; got != want {
		t.Fatalf("activity values=%d want %d", got, want)
	}
	for _, k := range []string{"#state", "#revision", "#last", "#expires"} {
		if _, ok := f.update.ExpressionAttributeNames[k]; !ok {
			t.Fatalf("activity missing %s", k)
		}
	}
	for _, k := range []string{":active", ":now", ":expiry", ":new", ":one"} {
		if _, ok := f.update.ExpressionAttributeValues[k]; !ok {
			t.Fatalf("activity missing %s", k)
		}
	}
	if err := store.Revoke(context.Background(), p, token); err != nil {
		t.Fatal(err)
	}
	if got, want := len(f.update.ExpressionAttributeNames), 2; got != want {
		t.Fatalf("revoke names=%d want %d", got, want)
	}
	if got, want := len(f.update.ExpressionAttributeValues), 3; got != want {
		t.Fatalf("revoke values=%d want %d", got, want)
	}
	for _, k := range []string{"#state", "#revision"} {
		if _, ok := f.update.ExpressionAttributeNames[k]; !ok {
			t.Fatalf("revoke missing %s", k)
		}
	}
	for _, k := range []string{":active", ":revoked", ":one"} {
		if _, ok := f.update.ExpressionAttributeValues[k]; !ok {
			t.Fatalf("revoke missing %s", k)
		}
	}
}

var _ Client = (*sessionInputClient)(nil)

func TestSessionUpdateDoesNotHideTransportError(t *testing.T) {
	f := &sessionInputClient{err: errors.New("network unavailable")}
	repo, _ := New(f, "data", "identity")
	store, _ := NewSessionStore(repo)
	store.now = func() time.Time { return time.Unix(1000, 0) }
	p := identity.Principal{Issuer: "issuer", Subject: "subject"}
	err := store.Activity(context.Background(), p, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	if !errors.Is(err, ErrOutcomeUnknown) || errors.Is(err, session.ErrInactive) {
		t.Fatalf("unexpected error: %v", err)
	}
}
