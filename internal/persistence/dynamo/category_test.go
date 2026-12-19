package dynamo

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"rui/internal/domain"
)

// categoryTransaction models a bounded subset of DynamoDB's transaction
// behavior; the real service must separately validate the expressions.
func (f *fakeDynamo) categoryTransaction(in *dynamodb.TransactWriteItemsInput) (*dynamodb.TransactWriteItemsOutput, error) {
	cancel := func() (*dynamodb.TransactWriteItemsOutput, error) {
		return nil, &types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{{Code: aws.String("ConditionalCheckFailed")}}}
	}
	if len(in.TransactItems) < 6 {
		return nil, errors.New("unexpected category transaction")
	}
	identity := in.TransactItems[0].ConditionCheck
	state := f.items[id(aws.ToString(identity.TableName), identity.Key)]
	if state == nil || state["state"].(*types.AttributeValueMemberS).Value != "ACTIVE" {
		return cancel()
	}
	epoch := in.TransactItems[1].ConditionCheck
	storedEpoch := f.items[id(aws.ToString(epoch.TableName), epoch.Key)]
	if storedEpoch == nil || storedEpoch["epoch"].(*types.AttributeValueMemberS).Value != epoch.ExpressionAttributeValues[":epoch"].(*types.AttributeValueMemberS).Value {
		return cancel()
	}
	update := in.TransactItems[2].Update
	meta := f.items[id(aws.ToString(update.TableName), update.Key)]
	if meta == nil || meta["state"].(*types.AttributeValueMemberS).Value != "ACTIVE" {
		return cancel()
	}
	put := in.TransactItems[3].Put
	old := f.items[id(aws.ToString(put.TableName), put.Item)]
	if rev, ok := put.ExpressionAttributeValues[":rev"]; ok {
		if old == nil || old["revision"].(*types.AttributeValueMemberN).Value != rev.(*types.AttributeValueMemberN).Value {
			return cancel()
		}
		var category CategoryVersion
		if err := attributevalue.UnmarshalMap(old, &category); err != nil {
			return nil, err
		}
		if category.Category.ID != put.ExpressionAttributeValues[":id"].(*types.AttributeValueMemberS).Value || category.Category.Name != put.ExpressionAttributeValues[":name"].(*types.AttributeValueMemberS).Value || category.Category.Kind != put.ExpressionAttributeValues[":kind"].(*types.AttributeValueMemberS).Value || category.Category.Archived {
			return cancel()
		}
	} else if old != nil {
		return cancel()
	}
	for _, action := range in.TransactItems[4:] {
		if action.Put != nil {
			if f.items[id(aws.ToString(action.Put.TableName), action.Put.Item)] != nil {
				return cancel()
			}
		}
		if action.Delete != nil {
			existing := f.items[id(aws.ToString(action.Delete.TableName), action.Delete.Key)]
			if existing == nil || existing["categoryId"].(*types.AttributeValueMemberS).Value != action.Delete.ExpressionAttributeValues[":id"].(*types.AttributeValueMemberS).Value {
				return cancel()
			}
		}
		if action.ConditionCheck != nil {
			c := action.ConditionCheck
			existing := f.items[id(aws.ToString(c.TableName), c.Key)]
			if existing == nil || existing["categoryId"].(*types.AttributeValueMemberS).Value != c.ExpressionAttributeValues[":id"].(*types.AttributeValueMemberS).Value {
				return cancel()
			}
		}
	}
	current, _ := strconv.ParseInt(meta["revision"].(*types.AttributeValueMemberN).Value, 10, 64)
	meta["revision"] = n(current + 1)
	f.items[id(aws.ToString(put.TableName), put.Item)] = clone(put.Item)
	for _, action := range in.TransactItems[4:] {
		if action.Put != nil {
			f.items[id(aws.ToString(action.Put.TableName), action.Put.Item)] = clone(action.Put.Item)
		}
		if action.Delete != nil {
			delete(f.items, id(aws.ToString(action.Delete.TableName), action.Delete.Key))
		}
	}
	if f.failAfterCommit {
		f.failAfterCommit = false
		return nil, errors.New("simulated lost response")
	}
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

func TestCategoryLifecycleReservationsAndIsolation(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}}
	a := Principal{Issuer: "issuer", Subject: "alice"}
	b := Principal{Issuer: "issuer", Subject: "bob"}
	f.seed(a, true)
	f.seed(b, true)
	r, _ := New(f, "data", "identity")
	ctx := context.Background()
	c := domain.Defaults()[6]
	c.ID = "a-home"
	f.failAfterCommit = true
	created, err := r.SaveCategory(ctx, a, "epoch-1", nil, c, "create-home")
	if err != nil || created.Revision != 1 {
		t.Fatalf("%+v %v", created, err)
	}
	if _, err = r.SaveCategory(ctx, a, "epoch-1", nil, c, "create-home"); err != nil {
		t.Fatal(err)
	}
	duplicate := c
	duplicate.ID = "another"
	duplicate.Name = "cAsA"
	if _, err = r.SaveCategory(ctx, a, "epoch-1", nil, duplicate, "duplicate"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err = r.SaveCategory(ctx, b, "epoch-1", nil, duplicate, "other-user"); err != nil {
		t.Fatal(err)
	}
	if _, err = r.GetCategory(ctx, b, c.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal(err)
	}
	c.Name = "CASA"
	renamed, err := r.SaveCategory(ctx, a, "epoch-1", &created, c, "same-normalized")
	if err != nil || renamed.Revision != 2 {
		t.Fatalf("%+v %v", renamed, err)
	}
	c.Name = "Moradia"
	renamed2, err := r.SaveCategory(ctx, a, "epoch-1", &renamed, c, "rename")
	if err != nil || renamed2.Revision != 3 {
		t.Fatalf("%+v %v", renamed2, err)
	}
	if _, err = r.SaveCategory(ctx, a, "epoch-1", &renamed, c, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	archived, err := r.ArchiveCategory(ctx, a, renamed2, "archive")
	if err != nil || !archived.Category.Archived {
		t.Fatalf("%+v %v", archived, err)
	}
	got, err := r.GetCategory(ctx, a, c.ID)
	if err != nil || !got.Category.Archived || got.Category.Name != "Moradia" {
		t.Fatalf("%+v %v", got, err)
	}
	replacement := c
	replacement.ID = "replacement"
	if _, err = r.SaveCategory(ctx, a, "epoch-1", nil, replacement, "reuse-name"); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentCategoryNamesOnlyOneSucceeds(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}}
	p := Principal{Issuer: "issuer", Subject: "alice"}
	f.seed(p, true)
	r, _ := New(f, "data", "identity")
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, id := range []string{"first", "second"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			c := domain.Defaults()[6]
			c.ID = id
			c.Name = "CASA"
			_, err := r.SaveCategory(context.Background(), p, "epoch-1", nil, c, "op-"+id)
			results <- err
		}(id)
	}
	wg.Wait()
	close(results)
	success, conflicts := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else if errors.Is(err, ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatalf("success=%d conflicts=%d", success, conflicts)
	}
	if !strings.HasPrefix(categoryNameKey("expense", "Casa"), "CATNAME#expense#") {
		t.Fatal("unexpected name key")
	}
}
