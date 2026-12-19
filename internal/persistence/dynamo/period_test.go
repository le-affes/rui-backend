package dynamo

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"rui/internal/domain"
)

// fakeDynamo models just the conditional transaction operations used here. It
// exercises application behavior but is not an AWS integration test.
type fakeDynamo struct {
	mu                sync.Mutex
	items             map[string]map[string]types.AttributeValue
	failAfterCommit   bool
	failBeforeCommit  bool
	pageSize          int
	queryCalls        int
	changeAtPage      int
	changeEpochAtPage int
}

func id(table string, item map[string]types.AttributeValue) string {
	return table + "|" + item["pk"].(*types.AttributeValueMemberS).Value + "|" + item["sk"].(*types.AttributeValueMemberS).Value
}
func clone(item map[string]types.AttributeValue) map[string]types.AttributeValue {
	out := make(map[string]types.AttributeValue, len(item))
	for k, v := range item {
		out[k] = v
	}
	return out
}
func (f *fakeDynamo) seed(p Principal, active bool) {
	pk, _ := principalKey(p)
	state := "ACTIVE"
	if !active {
		state = "DELETING"
	}
	i := key(pk, "IDENTITY")
	i["state"] = s(state)
	f.items[id("identity", i)] = i
	m := key(pk, "META")
	m["state"] = s(state)
	m["revision"] = n(1)
	f.items[id("data", m)] = m
	epoch := key("SYSTEM", "RESTORE_EPOCH")
	epoch["epoch"] = s("epoch-1")
	f.items[id("identity", epoch)] = epoch
}
func (f *fakeDynamo) GetItem(_ context.Context, in *dynamodb.GetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &dynamodb.GetItemOutput{Item: clone(f.items[id(aws.ToString(in.TableName), in.Key)])}, nil
}
func (f *fakeDynamo) TransactGetItems(_ context.Context, in *dynamodb.TransactGetItemsInput, _ ...func(*dynamodb.Options)) (*dynamodb.TransactGetItemsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := &dynamodb.TransactGetItemsOutput{}
	for _, item := range in.TransactItems {
		out.Responses = append(out.Responses, types.ItemResponse{Item: clone(f.items[id(aws.ToString(item.Get.TableName), item.Get.Key)])})
	}
	return out, nil
}
func (f *fakeDynamo) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pk := in.ExpressionAttributeValues[":pk"].(*types.AttributeValueMemberS).Value
	prefix := aws.ToString(in.TableName) + "|" + pk + "|"
	if required, ok := in.ExpressionAttributeValues[":prefix"].(*types.AttributeValueMemberS); ok {
		prefix += required.Value
	}
	var keys []string
	for k := range f.items {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	start := 0
	if len(in.ExclusiveStartKey) > 0 {
		previous := id(aws.ToString(in.TableName), in.ExclusiveStartKey)
		for start < len(keys) && keys[start] <= previous {
			start++
		}
	}
	end := len(keys)
	if f.pageSize > 0 && end > start+f.pageSize {
		end = start + f.pageSize
	}
	if in.Limit != nil && end > start+int(*in.Limit) {
		end = start + int(*in.Limit)
	}
	out := &dynamodb.QueryOutput{}
	for _, k := range keys[start:end] {
		out.Items = append(out.Items, clone(f.items[k]))
	}
	if end < len(keys) && end > start {
		item := f.items[keys[end-1]]
		out.LastEvaluatedKey = key(pk, item["sk"].(*types.AttributeValueMemberS).Value)
	}
	f.queryCalls++
	if f.changeAtPage > 0 && f.queryCalls == f.changeAtPage {
		meta := f.items[id("data", key(pk, "META"))]
		v, _ := strconv.ParseInt(meta["revision"].(*types.AttributeValueMemberN).Value, 10, 64)
		meta["revision"] = n(v + 1)
	}
	if f.changeEpochAtPage > 0 && f.queryCalls == f.changeEpochAtPage {
		f.items[id("identity", key("SYSTEM", "RESTORE_EPOCH"))]["epoch"] = s("epoch-2")
	}
	return out, nil
}
func (f *fakeDynamo) TransactWriteItems(_ context.Context, in *dynamodb.TransactWriteItemsInput, _ ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failBeforeCommit {
		f.failBeforeCommit = false
		return nil, errors.New("simulated connection loss")
	}
	if len(in.TransactItems) > 2 && in.TransactItems[0].ConditionCheck != nil && in.TransactItems[1].Put != nil {
		return f.bootstrapTransaction(in)
	}
	if len(in.TransactItems) >= 2 && in.TransactItems[0].ConditionCheck != nil && in.TransactItems[0].ConditionCheck.Key["pk"].(*types.AttributeValueMemberS).Value == "SYSTEM" {
		return f.accountDeletionTransaction(in)
	}
	if len(in.TransactItems) >= 5 && in.TransactItems[3].Put != nil {
		sk, ok := in.TransactItems[3].Put.Item["sk"].(*types.AttributeValueMemberS)
		if ok && strings.HasPrefix(sk.Value, "ENTRY#") {
			return f.entryTransaction(in)
		}
	}
	if len(in.TransactItems) >= 5 && in.TransactItems[3].ConditionCheck != nil && in.TransactItems[4].Delete != nil {
		return f.cleanupTransaction(in)
	}
	if len(in.TransactItems) >= 6 && in.TransactItems[3].ConditionCheck != nil {
		return f.occurrenceTransaction(in)
	}
	if len(in.TransactItems) != 5 {
		return f.categoryTransaction(in)
	}
	cancel := func() (*dynamodb.TransactWriteItemsOutput, error) {
		return nil, &types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{{Code: aws.String("ConditionalCheckFailed")}}}
	}
	if len(in.TransactItems) != 5 {
		return nil, errors.New("unexpected transaction")
	}
	c := in.TransactItems[0].ConditionCheck
	identity := f.items[id(aws.ToString(c.TableName), c.Key)]
	if identity == nil || identity["state"].(*types.AttributeValueMemberS).Value != "ACTIVE" {
		return cancel()
	}
	epochCheck := in.TransactItems[1].ConditionCheck
	epoch := f.items[id(aws.ToString(epochCheck.TableName), epochCheck.Key)]
	if epoch == nil || epoch["epoch"].(*types.AttributeValueMemberS).Value != epochCheck.ExpressionAttributeValues[":epoch"].(*types.AttributeValueMemberS).Value {
		return cancel()
	}
	u := in.TransactItems[2].Update
	meta := f.items[id(aws.ToString(u.TableName), u.Key)]
	if meta == nil || meta["state"].(*types.AttributeValueMemberS).Value != "ACTIVE" {
		return cancel()
	}
	put := in.TransactItems[3].Put
	old := f.items[id(aws.ToString(put.TableName), put.Item)]
	if expected, ok := put.ExpressionAttributeValues[":expected"]; ok {
		if old == nil || old["revision"].(*types.AttributeValueMemberN).Value != expected.(*types.AttributeValueMemberN).Value {
			return cancel()
		}
	} else if old != nil {
		return cancel()
	}
	op := in.TransactItems[4].Put
	if f.items[id(aws.ToString(op.TableName), op.Item)] != nil {
		return cancel()
	}
	current, _ := strconv.ParseInt(meta["revision"].(*types.AttributeValueMemberN).Value, 10, 64)
	meta["revision"] = n(current + 1)
	f.items[id(aws.ToString(put.TableName), put.Item)] = clone(put.Item)
	f.items[id(aws.ToString(op.TableName), op.Item)] = clone(op.Item)
	if f.failAfterCommit {
		f.failAfterCommit = false
		return nil, errors.New("simulated lost response")
	}
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

func TestSnapshotPaginationIsolationAndConcurrentChange(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}, pageSize: 1}
	a := Principal{Issuer: "issuer", Subject: "alice"}
	b := Principal{Issuer: "issuer", Subject: "bob"}
	f.seed(a, true)
	f.seed(b, true)
	r, _ := New(f, "data", "identity")
	ctx := context.Background()
	p := domain.Period{From: "2026-12-01", To: "2026-12-31"}
	if _, err := r.PutPeriod(ctx, a, "2026-12", "epoch-1", 0, &p, "create"); err != nil {
		t.Fatal(err)
	}
	items, err := r.ReadSnapshot(ctx, a, 10, 10)
	if err != nil || len(items.Items) != 3 || items.Epoch != "epoch-1" || items.Revision != 2 {
		t.Fatalf("snapshot=%+v error=%v", items, err)
	}
	other, err := r.ReadSnapshot(ctx, b, 10, 10)
	if err != nil || len(other.Items) != 1 {
		t.Fatalf("snapshot=%+v error=%v", other, err)
	}
	f.queryCalls = 0
	f.changeAtPage = 1
	items, err = r.ReadSnapshot(ctx, a, 10, 10)
	if !errors.Is(err, ErrReadChanged) || items != nil {
		t.Fatalf("items=%v error=%v", items, err)
	}
	f.changeAtPage = 0
	f.queryCalls = 0
	f.changeEpochAtPage = 1
	items, err = r.ReadSnapshot(ctx, a, 10, 10)
	if !errors.Is(err, ErrReadChanged) || items != nil {
		t.Fatalf("epoch change: items=%v error=%v", items, err)
	}
	f.changeEpochAtPage = 0
	if _, err = r.PutPeriod(ctx, a, "2026-12", "epoch-1", 1, nil, "old-epoch"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale epoch write: %v", err)
	}
	items, err = r.ReadSnapshot(ctx, a, 1, 10)
	if !errors.Is(err, ErrReadLimit) || items != nil {
		t.Fatalf("items=%v error=%v", items, err)
	}
}

func TestPeriodsConflictTombstoneAndIsolation(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}}
	a := Principal{Issuer: "issuer", Subject: "alice"}
	b := Principal{Issuer: "issuer", Subject: "bob"}
	f.seed(a, true)
	f.seed(b, true)
	r, _ := New(f, "data", "identity")
	ctx := context.Background()
	p := domain.Period{From: "2026-12-06", To: "2027-01-02"}
	got, err := r.PutPeriod(ctx, a, "2026-12", "epoch-1", 0, &p, "one")
	if err != nil || got.Revision != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err = r.PutPeriod(ctx, a, "2026-12", "epoch-1", 0, &p, "two"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	got, err = r.PutPeriod(ctx, a, "2026-12", "epoch-1", 1, nil, "reset")
	if err != nil || !got.IsDefault || got.Revision != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err = r.PutPeriod(ctx, a, "2026-12", "epoch-1", 0, &p, "old-absence"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	other, err := r.GetPeriod(ctx, b, "2026-12")
	if err != nil || other.Revision != 0 || !other.IsDefault {
		t.Fatalf("%+v %v", other, err)
	}
	other, err = r.PutPeriod(ctx, b, "2026-12", "epoch-1", 0, &p, "one")
	if err != nil || other.Revision != 1 {
		t.Fatalf("%+v %v", other, err)
	}
}

func TestPeriodsIdempotencyUnknownOutcomeAndBlockedAccount(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}}
	a := Principal{Issuer: "issuer", Subject: "alice"}
	disabled := Principal{Issuer: "issuer", Subject: "deleted"}
	f.seed(a, true)
	f.seed(disabled, false)
	r, _ := New(f, "data", "identity")
	ctx := context.Background()
	p := domain.Period{From: "2026-12-01", To: "2026-12-31"}
	f.failAfterCommit = true
	got, err := r.PutPeriod(ctx, a, "2026-12", "epoch-1", 0, &p, "request")
	if err != nil || got.Revision != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = r.PutPeriod(ctx, a, "2026-12", "epoch-1", 0, &p, "request")
	if err != nil || got.Revision != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err = r.PutPeriod(ctx, a, "2026-12", "epoch-1", 1, nil, "request"); !errors.Is(err, ErrIdempotency) {
		t.Fatal(err)
	}
	f.failBeforeCommit = true
	if _, err = r.PutPeriod(ctx, a, "2026-12", "epoch-1", 1, nil, "unknown"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	if _, err = r.PutPeriod(ctx, a, "2026-12", "epoch-1", 1, nil, "unknown"); err != nil {
		t.Fatal(err)
	}
	if _, err = r.PutPeriod(ctx, disabled, "2026-12", "epoch-1", 0, &p, "blocked"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	pk, _ := principalKey(a)
	f.items[id("identity", key(pk, "IDENTITY"))]["state"] = s("DELETING")
	if _, err = r.PutPeriod(ctx, a, "2026-12", "epoch-1", 0, &p, "request"); !errors.Is(err, ErrConflict) {
		t.Fatalf("replay after blocking: %v", err)
	}
	if _, err = r.GetPeriod(ctx, a, "2026-12"); !errors.Is(err, ErrConflict) {
		t.Fatalf("read after blocking: %v", err)
	}
}

func TestConcurrentPeriodCreationHasOneWinner(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}}
	p := Principal{Issuer: "issuer", Subject: "alice"}
	f.seed(p, true)
	r, _ := New(f, "data", "identity")
	period := domain.Period{From: "2026-12-01", To: "2026-12-31"}
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, op := range []string{"a", "b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_, err := r.PutPeriod(context.Background(), p, "2026-12", "epoch-1", 0, &period, id)
			results <- err
		}(op)
	}
	wg.Wait()
	close(results)
	successes, conflicts := 0, 0
	for err := range results {
		if err == nil {
			successes++
		} else if errors.Is(err, ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("success=%d conflict=%d", successes, conflicts)
	}
}
