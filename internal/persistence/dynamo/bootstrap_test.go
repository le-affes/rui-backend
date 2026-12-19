package dynamo

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"rui/internal/domain"
)

func (f *fakeDynamo) bootstrapTransaction(in *dynamodb.TransactWriteItemsInput) (*dynamodb.TransactWriteItemsOutput, error) {
	check := in.TransactItems[0].ConditionCheck
	epoch := f.items[id(aws.ToString(check.TableName), check.Key)]
	if epoch == nil || epoch["epoch"].(*types.AttributeValueMemberS).Value != check.ExpressionAttributeValues[":epoch"].(*types.AttributeValueMemberS).Value {
		return cancelled()
	}
	seen := map[string]bool{}
	for _, item := range in.TransactItems[1:] {
		if item.Put == nil {
			return nil, errors.New("unexpected initialization action")
		}
		k := id(aws.ToString(item.Put.TableName), item.Put.Item)
		if f.items[k] != nil || seen[k] {
			return cancelled()
		}
		seen[k] = true
	}
	for _, item := range in.TransactItems[1:] {
		f.items[id(aws.ToString(item.Put.TableName), item.Put.Item)] = clone(item.Put.Item)
	}
	if f.failAfterCommit {
		f.failAfterCommit = false
		return nil, errors.New("simulated lost initialization response")
	}
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

func TestInitializeAccountDefaultsAndNoResurrection(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}}
	epoch := key("SYSTEM", "RESTORE_EPOCH")
	epoch["epoch"] = s("epoch-1")
	f.items[id("identity", epoch)] = epoch
	r, _ := New(f, "data", "identity")
	p := Principal{Issuer: "issuer", Subject: "alice"}
	ctx := context.Background()
	f.failAfterCommit = true
	if err := r.InitializeAccount(ctx, p, "epoch-1", "init"); err != nil {
		t.Fatal(err)
	}
	if err := r.InitializeAccount(ctx, p, "epoch-1", "init"); err != nil {
		t.Fatal(err)
	}
	if err := r.InitializeAccount(ctx, p, "epoch-1", "another"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	for _, category := range domain.Defaults() {
		got, err := r.GetCategory(ctx, p, category.ID)
		if err != nil || got.Category != category || got.Revision != 1 {
			t.Fatalf("category %+v: %+v %v", category, got, err)
		}
	}
	pk, _ := principalKey(p)
	f.items[id("identity", key(pk, "IDENTITY"))]["state"] = s("DELETING")
	if err := r.InitializeAccount(ctx, p, "epoch-1", "init"); !errors.Is(err, ErrConflict) {
		t.Fatalf("reactivation: %v", err)
	}
}
