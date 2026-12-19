package dynamo

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"rui/internal/domain"
)

func (f *fakeDynamo) accountDeletionTransaction(in *dynamodb.TransactWriteItemsInput) (*dynamodb.TransactWriteItemsOutput, error) {
	check := in.TransactItems[0].ConditionCheck
	epoch := f.items[id(aws.ToString(check.TableName), check.Key)]
	if epoch == nil || epoch["epoch"].(*types.AttributeValueMemberS).Value != check.ExpressionAttributeValues[":epoch"].(*types.AttributeValueMemberS).Value {
		return cancelled()
	}
	if len(in.TransactItems) == 3 && in.TransactItems[1].Update != nil && in.TransactItems[2].Update != nil {
		i := in.TransactItems[1].Update
		m := in.TransactItems[2].Update
		identity := f.items[id(aws.ToString(i.TableName), i.Key)]
		meta := f.items[id(aws.ToString(m.TableName), m.Key)]
		if identity == nil || meta == nil || identity["state"].(*types.AttributeValueMemberS).Value != "ACTIVE" || meta["state"].(*types.AttributeValueMemberS).Value != "ACTIVE" || identity["deletionId"] != nil {
			return cancelled()
		}
		identity["state"] = s("DELETING")
		identity["deletionId"] = i.ExpressionAttributeValues[":id"]
		meta["state"] = s("DELETING")
		v, _ := strconv.ParseInt(meta["revision"].(*types.AttributeValueMemberN).Value, 10, 64)
		meta["revision"] = n(v + 1)
	} else {
		var table string
		var keyData map[string]types.AttributeValue
		var values map[string]types.AttributeValue
		if in.TransactItems[1].ConditionCheck != nil {
			item := in.TransactItems[1].ConditionCheck
			table = aws.ToString(item.TableName)
			keyData = item.Key
			values = item.ExpressionAttributeValues
		} else {
			item := in.TransactItems[1].Update
			table = aws.ToString(item.TableName)
			keyData = item.Key
			values = item.ExpressionAttributeValues
		}
		identity := f.items[id(table, keyData)]
		if identity == nil || identity["state"].(*types.AttributeValueMemberS).Value != "DELETING" || identity["deletionId"].(*types.AttributeValueMemberS).Value != values[":id"].(*types.AttributeValueMemberS).Value {
			return cancelled()
		}
		if in.TransactItems[1].Update != nil {
			identity["financialDataRemoved"] = &types.AttributeValueMemberBOOL{Value: true}
		}
		for _, item := range in.TransactItems[2:] {
			if item.Delete == nil {
				return nil, errors.New("unexpected deletion action")
			}
			delete(f.items, id(aws.ToString(item.Delete.TableName), item.Delete.Key))
		}
	}
	if f.failAfterCommit {
		f.failAfterCommit = false
		return nil, errors.New("simulated lost deletion response")
	}
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

func TestAccountFinancialDeletionResumesAndKeepsTombstone(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}}
	epoch := key("SYSTEM", "RESTORE_EPOCH")
	epoch["epoch"] = s("epoch-1")
	f.items[id("identity", epoch)] = epoch
	r, _ := New(f, "data", "identity")
	p := Principal{Issuer: "issuer", Subject: "alice"}
	other := Principal{Issuer: "issuer", Subject: "bob"}
	ctx := context.Background()
	if err := r.InitializeAccount(ctx, p, "epoch-1", "init-a"); err != nil {
		t.Fatal(err)
	}
	if err := r.InitializeAccount(ctx, other, "epoch-1", "init-b"); err != nil {
		t.Fatal(err)
	}
	f.failAfterCommit = true
	if err := r.BeginAccountDeletion(ctx, p, "epoch-1", "deletion-a"); err != nil {
		t.Fatal(err)
	}
	if err := r.BeginAccountDeletion(ctx, p, "epoch-1", "other-deletion"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := r.GetPeriod(ctx, p, "2026-12"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	custom := domain.Period{From: "2026-12-01", To: "2026-12-31"}
	if _, err := r.PutPeriod(ctx, p, "2026-12", "epoch-1", 0, &custom, "blocked"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	f.failAfterCommit = true
	if _, err := r.DeleteFinancialBatch(ctx, p, "epoch-1", "deletion-a", 2); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	done := false
	for i := 0; i < 20; i++ {
		result, err := r.DeleteFinancialBatch(ctx, p, "epoch-1", "deletion-a", 2)
		if err != nil {
			t.Fatal(err)
		}
		if result.FinancialDataRemoved {
			done = true
			break
		}
	}
	if !done {
		t.Fatal("financial cleanup incomplete")
	}
	pk, _ := principalKey(p)
	identity := f.items[id("identity", key(pk, "IDENTITY"))]
	if identity["state"].(*types.AttributeValueMemberS).Value != "DELETING" || !identity["financialDataRemoved"].(*types.AttributeValueMemberBOOL).Value {
		t.Fatal("missing deletion tombstone")
	}
	if err := r.BeginAccountDeletion(ctx, p, "epoch-1", "deletion-a"); err != nil {
		t.Fatal(err)
	}
	if err := r.InitializeAccount(ctx, p, "epoch-1", "again"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := r.GetCategory(ctx, other, "home"); err != nil {
		t.Fatalf("other user affected: %v", err)
	}
	if f.items[id("identity", key("SYSTEM", "RESTORE_EPOCH"))] == nil {
		t.Fatal("epoch deleted")
	}
}
