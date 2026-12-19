package dynamo

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"rui/internal/domain"
)

func cancelled() (*dynamodb.TransactWriteItemsOutput, error) {
	return nil, &types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{{Code: aws.String("ConditionalCheckFailed")}}}
}
func (f *fakeDynamo) mutationGuards(in *dynamodb.TransactWriteItemsInput) (map[string]types.AttributeValue, bool) {
	i := in.TransactItems[0].ConditionCheck
	identity := f.items[id(aws.ToString(i.TableName), i.Key)]
	e := in.TransactItems[1].ConditionCheck
	epoch := f.items[id(aws.ToString(e.TableName), e.Key)]
	u := in.TransactItems[2].Update
	meta := f.items[id(aws.ToString(u.TableName), u.Key)]
	if identity == nil || epoch == nil || meta == nil || identity["state"].(*types.AttributeValueMemberS).Value != "ACTIVE" || meta["state"].(*types.AttributeValueMemberS).Value != "ACTIVE" || epoch["epoch"].(*types.AttributeValueMemberS).Value != e.ExpressionAttributeValues[":epoch"].(*types.AttributeValueMemberS).Value {
		return nil, false
	}
	return meta, true
}
func advance(meta map[string]types.AttributeValue) {
	current, _ := strconv.ParseInt(meta["revision"].(*types.AttributeValueMemberN).Value, 10, 64)
	meta["revision"] = n(current + 1)
}

// These mocks model only operations used by the tests, not the DynamoDB
// expression engine. Real service validation lives in the integration suite.
func (f *fakeDynamo) entryTransaction(in *dynamodb.TransactWriteItemsInput) (*dynamodb.TransactWriteItemsOutput, error) {
	meta, ok := f.mutationGuards(in)
	if !ok {
		return cancelled()
	}
	put := in.TransactItems[3].Put
	old := f.items[id(aws.ToString(put.TableName), put.Item)]
	if rev, has := put.ExpressionAttributeValues[":rev"]; has {
		if old == nil || !reflect.DeepEqual(old["revision"], rev) || !reflect.DeepEqual(old["entry"], put.ExpressionAttributeValues[":old"]) || !reflect.DeepEqual(old["ruleSequence"], put.ExpressionAttributeValues[":rule"]) || !reflect.DeepEqual(old["exclusionEpoch"], put.ExpressionAttributeValues[":exclusion"]) {
			return cancelled()
		}
		if deleted, ok := old["deleted"].(*types.AttributeValueMemberBOOL); ok && deleted.Value {
			return cancelled()
		}
	} else if old != nil {
		return cancelled()
	}
	for _, a := range in.TransactItems[4:] {
		if a.Put != nil && f.items[id(aws.ToString(a.Put.TableName), a.Put.Item)] != nil {
			return cancelled()
		}
		if a.ConditionCheck != nil {
			c := a.ConditionCheck
			data := f.items[id(aws.ToString(c.TableName), c.Key)]
			if data == nil {
				return cancelled()
			}
			var category CategoryVersion
			if err := attributevalue.UnmarshalMap(data, &category); err != nil {
				return nil, err
			}
			if category.Category.ID != c.ExpressionAttributeValues[":id"].(*types.AttributeValueMemberS).Value || category.Category.Kind != c.ExpressionAttributeValues[":kind"].(*types.AttributeValueMemberS).Value {
				return cancelled()
			}
			if _, requiresActive := c.ExpressionAttributeValues[":active"]; requiresActive && category.Category.Archived {
				return cancelled()
			}
		}
	}
	advance(meta)
	f.items[id(aws.ToString(put.TableName), put.Item)] = clone(put.Item)
	for _, a := range in.TransactItems[4:] {
		if a.Put != nil {
			f.items[id(aws.ToString(a.Put.TableName), a.Put.Item)] = clone(a.Put.Item)
		}
	}
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

func (f *fakeDynamo) occurrenceTransaction(in *dynamodb.TransactWriteItemsInput) (*dynamodb.TransactWriteItemsOutput, error) {
	meta, ok := f.mutationGuards(in)
	if !ok {
		return cancelled()
	}
	parent := in.TransactItems[3].ConditionCheck
	entry := f.items[id(aws.ToString(parent.TableName), parent.Key)]
	if entry == nil || !reflect.DeepEqual(entry["revision"], parent.ExpressionAttributeValues[":rev"]) || !reflect.DeepEqual(entry["entry"], parent.ExpressionAttributeValues[":entry"]) || !reflect.DeepEqual(entry["ruleSequence"], parent.ExpressionAttributeValues[":rule"]) || !reflect.DeepEqual(entry["exclusionEpoch"], parent.ExpressionAttributeValues[":exclusion"]) {
		return cancelled()
	}
	if deleted, ok := entry["deleted"].(*types.AttributeValueMemberBOOL); ok && deleted.Value {
		return cancelled()
	}
	put := in.TransactItems[4].Put
	old := f.items[id(aws.ToString(put.TableName), put.Item)]
	if rev, has := put.ExpressionAttributeValues[":rev"]; has {
		if old == nil || !reflect.DeepEqual(old["revision"], rev) || !reflect.DeepEqual(old["state"], put.ExpressionAttributeValues[":state"]) || !reflect.DeepEqual(old["entryId"], put.ExpressionAttributeValues[":id"]) || !reflect.DeepEqual(old["month"], put.ExpressionAttributeValues[":month"]) {
			return cancelled()
		}
	} else if old != nil {
		return cancelled()
	}
	op := in.TransactItems[5].Put
	if f.items[id(aws.ToString(op.TableName), op.Item)] != nil {
		return cancelled()
	}
	advance(meta)
	f.items[id(aws.ToString(put.TableName), put.Item)] = clone(put.Item)
	f.items[id(aws.ToString(op.TableName), op.Item)] = clone(op.Item)
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

func (f *fakeDynamo) cleanupTransaction(in *dynamodb.TransactWriteItemsInput) (*dynamodb.TransactWriteItemsOutput, error) {
	meta, ok := f.mutationGuards(in)
	if !ok {
		return cancelled()
	}
	parent := in.TransactItems[3].ConditionCheck
	entry := f.items[id(aws.ToString(parent.TableName), parent.Key)]
	if entry == nil || !reflect.DeepEqual(entry["revision"], parent.ExpressionAttributeValues[":rev"]) || !reflect.DeepEqual(entry["entry"], parent.ExpressionAttributeValues[":entry"]) || !reflect.DeepEqual(entry["ruleSequence"], parent.ExpressionAttributeValues[":rule"]) || !reflect.DeepEqual(entry["exclusionEpoch"], parent.ExpressionAttributeValues[":exclusion"]) {
		return cancelled()
	}
	deleted, ok := entry["deleted"].(*types.AttributeValueMemberBOOL)
	if !ok || !deleted.Value {
		return cancelled()
	}
	advance(meta)
	for _, item := range in.TransactItems[4:] {
		if item.Delete == nil {
			return nil, errors.New("unexpected cleanup action")
		}
		delete(f.items, id(aws.ToString(item.Delete.TableName), item.Delete.Key))
	}
	if f.failAfterCommit {
		f.failAfterCommit = false
		return nil, errors.New("simulated lost cleanup response")
	}
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

func TestConcurrentMarkAndExclusionCannotBothSucceed(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}}
	p := Principal{Issuer: "issuer", Subject: "alice"}
	f.seed(p, true)
	r, _ := New(f, "data", "identity")
	entry := domain.Entry{ID: "rent", Name: "Aluguel", Kind: "expense", Amount: 100, Frequency: "monthly", Start: "2026-01"}
	if _, err := r.SaveEntry(context.Background(), p, "epoch-1", nil, entry, "entry"); err != nil {
		t.Fatal(err)
	}
	prior, err := r.GetOccurrence(context.Background(), p, "rent", "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, action := range []OccurrenceAction{Mark, Exclude} {
		wg.Add(1)
		go func(a OccurrenceAction) {
			defer wg.Done()
			_, err := r.ChangeOccurrence(context.Background(), p, prior, a, "action-"+string(a))
			results <- err
		}(action)
	}
	wg.Wait()
	close(results)
	success, conflict := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else if errors.Is(err, ErrConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("success=%d conflict=%d", success, conflict)
	}
}

func TestEntryEditConflictsWithStaleOccurrenceWrite(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}}
	p := Principal{Issuer: "issuer", Subject: "alice"}
	f.seed(p, true)
	r, _ := New(f, "data", "identity")
	e := domain.Entry{ID: "rent", Name: "Aluguel", Kind: "expense", Amount: 100, Frequency: "monthly", Start: "2026-01"}
	created, err := r.SaveEntry(context.Background(), p, "epoch-1", nil, e, "entry")
	if err != nil {
		t.Fatal(err)
	}
	prior, err := r.GetOccurrence(context.Background(), p, "rent", "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	e.End = "2026-06"
	if _, err = r.SaveEntry(context.Background(), p, "epoch-1", &created, e, "edit"); err != nil {
		t.Fatal(err)
	}
	if _, err = r.ChangeOccurrence(context.Background(), p, prior, Mark, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}

func TestDeletedSeriesCannotBeRecreatedOrMarked(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}}
	p := Principal{Issuer: "issuer", Subject: "alice"}
	f.seed(p, true)
	r, _ := New(f, "data", "identity")
	e := domain.Entry{ID: "rent", Name: "Aluguel", Kind: "expense", Amount: 100, Frequency: "monthly", Start: "2026-01"}
	created, err := r.SaveEntry(context.Background(), p, "epoch-1", nil, e, "create")
	if err != nil {
		t.Fatal(err)
	}
	prior, err := r.GetOccurrence(context.Background(), p, "rent", "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := r.DeleteEntry(context.Background(), p, created, "delete")
	if err != nil || !deleted.Deleted {
		t.Fatalf("%+v %v", deleted, err)
	}
	if _, err = r.GetEntry(context.Background(), p, "rent"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = r.GetOccurrence(context.Background(), p, "rent", "2026-12"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = r.SaveEntry(context.Background(), p, "epoch-1", nil, e, "recreate"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err = r.ChangeOccurrence(context.Background(), p, prior, Mark, "stale-mark"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}

func TestCleanupDeletedEntryResumesAfterUnknownOutcome(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}}
	p := Principal{Issuer: "issuer", Subject: "alice"}
	f.seed(p, true)
	r, _ := New(f, "data", "identity")
	ctx := context.Background()
	e := domain.Entry{ID: "rent", Name: "Aluguel", Kind: "expense", Amount: 100, Frequency: "monthly", Start: "2026-01"}
	created, err := r.SaveEntry(ctx, p, "epoch-1", nil, e, "create")
	if err != nil {
		t.Fatal(err)
	}
	for _, month := range []domain.Month{"2026-11", "2026-12"} {
		occ, err := r.GetOccurrence(ctx, p, e.ID, month)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.ChangeOccurrence(ctx, p, occ, Mark, "mark-"+string(month)); err != nil {
			t.Fatal(err)
		}
	}
	e.Amount = 200
	updated, err := r.SaveEntry(ctx, p, "epoch-1", &created, e, "edit")
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := r.DeleteEntry(ctx, p, updated, "delete")
	if err != nil {
		t.Fatal(err)
	}
	f.failAfterCommit = true
	if _, err = r.CleanupDeletedEntry(ctx, p, deleted, 1); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	for attempts := 0; attempts < 5; attempts++ {
		result, err := r.CleanupDeletedEntry(ctx, p, deleted, 1)
		if err != nil {
			t.Fatal(err)
		}
		if result.Done {
			break
		}
		if attempts == 4 {
			t.Fatal("cleanup did not finish")
		}
	}
	pk, _ := principalKey(p)
	for _, sk := range []string{occurrenceKey(e.ID, "2026-11"), occurrenceKey(e.ID, "2026-12"), ruleKey(e.ID, 1)} {
		if f.items[id("data", key(pk, sk))] != nil {
			t.Fatalf("child remains: %s", sk)
		}
	}
	if _, err = r.GetEntry(ctx, p, e.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = r.SaveEntry(ctx, p, "epoch-1", nil, e, "reuse"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}
