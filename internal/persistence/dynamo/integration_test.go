//go:build integration

package dynamo

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"rui/internal/domain"
)

const testAccount = "371181325913"
const testRegion = "us-east-1"
const testDataTable = "rui-test-data"
const testIdentityTable = "rui-test-identity"

type queryHookClient struct {
	*dynamodb.Client
	called bool
	hook   func(context.Context) error
}

func (c *queryHookClient) Query(ctx context.Context, in *dynamodb.QueryInput, opts ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	out, err := c.Client.Query(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	if !c.called {
		c.called = true
		if err := c.hook(ctx); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Every integration test calls this preflight before writing any test data.
// Explicit endpoints and account checks ensure no DynamoDB Local or accidental
// account/region/table is used. The global restoration record is read only.
func integrationClient(t *testing.T) *dynamodb.Client {
	t.Helper()
	if os.Getenv("RUI_TEST_CONFIRM") != "ISOLATED_TABLES_ONLY" {
		t.Skip("set RUI_TEST_CONFIRM=ISOLATED_TABLES_ONLY with dedicated test tables")
	}
	if os.Getenv("RUI_TEST_DATA_TABLE") != testDataTable || os.Getenv("RUI_TEST_IDENTITY_TABLE") != testIdentityTable || os.Getenv("RUI_TEST_AWS_REGION") != testRegion || os.Getenv("RUI_TEST_DYNAMO_ENDPOINT") != "" {
		t.Fatal("expected the authorized test tables in us-east-1, with no custom endpoint")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(testRegion), config.WithSharedConfigProfile("rui"))
	if err != nil {
		t.Fatalf("load AWS profile rui: %v", err)
	}
	identityClient := sts.NewFromConfig(cfg, func(o *sts.Options) { o.BaseEndpoint = aws.String("https://sts.us-east-1.amazonaws.com") })
	identity, err := identityClient.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		t.Fatalf("verify AWS account: %v", err)
	}
	if aws.ToString(identity.Account) != testAccount {
		t.Fatalf("AWS account mismatch; no writes performed")
	}
	client := dynamodb.NewFromConfig(cfg, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String("https://dynamodb.us-east-1.amazonaws.com") })
	for _, name := range []string{testDataTable, testIdentityTable} {
		out, err := client.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(name)})
		if err != nil {
			t.Fatalf("describe test table %s: %v", name, err)
		}
		if out.Table == nil || aws.ToString(out.Table.TableArn) != "arn:aws:dynamodb:"+testRegion+":"+testAccount+":table/"+name || out.Table.TableStatus != types.TableStatusActive {
			t.Fatalf("table identity or state mismatch: %s", name)
		}
		attrs := map[string]types.ScalarAttributeType{}
		for _, a := range out.Table.AttributeDefinitions {
			attrs[aws.ToString(a.AttributeName)] = a.AttributeType
		}
		keys := map[string]types.KeyType{}
		for _, k := range out.Table.KeySchema {
			keys[aws.ToString(k.AttributeName)] = k.KeyType
		}
		if len(keys) != 2 || keys["pk"] != types.KeyTypeHash || keys["sk"] != types.KeyTypeRange || attrs["pk"] != types.ScalarAttributeTypeS || attrs["sk"] != types.ScalarAttributeTypeS {
			t.Fatalf("unexpected key schema: %s", name)
		}
	}
	epoch, err := client.GetItem(ctx, &dynamodb.GetItemInput{TableName: aws.String(testIdentityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConsistentRead: aws.Bool(true)})
	if err != nil {
		t.Fatalf("read restoration epoch: %v", err)
	}
	value, ok := epoch.Item["epoch"].(*types.AttributeValueMemberS)
	if !ok || value.Value == "" {
		t.Fatal("missing restoration epoch")
	}
	initialRecord := epoch.Item
	t.Cleanup(func() {
		checkCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		check, err := client.GetItem(checkCtx, &dynamodb.GetItemInput{TableName: aws.String(testIdentityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConsistentRead: aws.Bool(true)})
		if err != nil {
			t.Errorf("verify restoration epoch: %v", err)
			return
		}
		if !reflect.DeepEqual(check.Item, initialRecord) {
			t.Error("restoration record changed during test")
		}
	})
	t.Logf("confirmed account %s, region %s, tables %s and %s", testAccount, testRegion, testDataTable, testIdentityTable)
	return client
}

func verifySyntheticCleanup(t *testing.T, client *dynamodb.Client, pk string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, table := range []string{testDataTable, testIdentityTable} {
		out, err := client.Query(ctx, &dynamodb.QueryInput{TableName: aws.String(table), KeyConditionExpression: aws.String("pk = :pk"), ExpressionAttributeValues: map[string]types.AttributeValue{":pk": s(pk)}, ConsistentRead: aws.Bool(true), Limit: aws.Int32(1)})
		if err != nil {
			t.Errorf("verify cleanup in %s: %v", table, err)
			continue
		}
		if len(out.Items) > 0 {
			t.Errorf("synthetic records remain in %s", table)
		}
	}
}

// The tests write only synthetic records into existing, verified test tables.
func TestIntegrationPeriod(t *testing.T) {
	client := integrationClient(t)
	dataTable, identityTable := testDataTable, testIdentityTable
	repo, err := New(client, dataTable, identityTable)
	if err != nil {
		t.Fatal(err)
	}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	principal := Principal{Issuer: "rui-integration-test", Subject: hex.EncodeToString(random[:])}
	pk, _ := principalKey(principal)
	t.Logf("synthetic partition for cleanup: %s", pk)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	identity := key(pk, "IDENTITY")
	identity["state"] = s("ACTIVE")
	meta := key(pk, "META")
	meta["state"] = s("ACTIVE")
	meta["revision"] = n(1)
	var cleanup []struct{ table, sk string }
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, target := range cleanup {
			if _, e := client.DeleteItem(cleanupCtx, &dynamodb.DeleteItemInput{TableName: aws.String(target.table), Key: key(pk, target.sk)}); e != nil {
				t.Errorf("cleanup of synthetic test record failed: %v", e)
			}
		}
		verifySyntheticCleanup(t, client, pk)
	})
	for _, seed := range []struct {
		table string
		item  map[string]types.AttributeValue
	}{{identityTable, identity}, {dataTable, meta}} {
		if _, err = client.PutItem(ctx, &dynamodb.PutItemInput{TableName: aws.String(seed.table), Item: seed.item, ConditionExpression: aws.String("attribute_not_exists(pk)")}); err != nil {
			t.Fatal(err)
		}
		cleanup = append(cleanup, struct{ table, sk string }{seed.table, seed.item["sk"].(*types.AttributeValueMemberS).Value})
	}
	// These keys belong to the synthetic account; clean them even if a write
	// later times out. A failed setup can leave an orphan on an unknown outcome.
	h := sha256.Sum256([]byte("integration-create"))
	hConflict := sha256.Sum256([]byte("integration-conflict"))
	cleanup = append(cleanup, struct{ table, sk string }{dataTable, "PERIOD#2026-12"}, struct{ table, sk string }{dataTable, "OP#" + hex.EncodeToString(h[:])})
	cleanup = append(cleanup, struct{ table, sk string }{dataTable, "OP#" + hex.EncodeToString(hConflict[:])})
	p := domain.Period{From: "2026-12-06", To: "2027-01-02"}
	initial, err := repo.GetPeriod(ctx, principal, "2026-12")
	if err != nil {
		t.Fatalf("test identity table needs a SYSTEM/RESTORE_EPOCH item: %v", err)
	}
	if _, err = repo.PutPeriod(ctx, principal, "2026-12", initial.Epoch, 0, &p, "integration-create"); err != nil {
		t.Fatal(err)
	}
	got, err := repo.GetPeriod(ctx, principal, "2026-12")
	if err != nil || got.Revision != 1 || got.From != p.From || got.To != p.To {
		t.Fatalf("unexpected period: %+v, %v", got, err)
	}
	if _, err = repo.PutPeriod(ctx, principal, "2026-12", initial.Epoch, 0, &p, "integration-create"); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.PutPeriod(ctx, principal, "2026-12", initial.Epoch, 0, &p, "integration-conflict"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected conflict: %v", err)
	}
}

func TestIntegrationCategory(t *testing.T) {
	client := integrationClient(t)
	repo, err := New(client, testDataTable, testIdentityTable)
	if err != nil {
		t.Fatal(err)
	}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	p := Principal{Issuer: "rui-integration-test", Subject: hex.EncodeToString(random[:])}
	pk, _ := principalKey(p)
	t.Logf("synthetic partition for cleanup: %s", pk)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var cleanup []struct{ table, sk string }
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, target := range cleanup {
			if _, e := client.DeleteItem(cleanupCtx, &dynamodb.DeleteItemInput{TableName: aws.String(target.table), Key: key(pk, target.sk)}); e != nil {
				t.Errorf("cleanup of synthetic record failed: %v", e)
			}
		}
		verifySyntheticCleanup(t, client, pk)
	})
	identity := key(pk, "IDENTITY")
	identity["state"] = s("ACTIVE")
	meta := key(pk, "META")
	meta["state"] = s("ACTIVE")
	meta["revision"] = n(1)
	for _, seed := range []struct {
		table string
		item  map[string]types.AttributeValue
	}{{testIdentityTable, identity}, {testDataTable, meta}} {
		if _, err = client.PutItem(ctx, &dynamodb.PutItemInput{TableName: aws.String(seed.table), Item: seed.item, ConditionExpression: aws.String("attribute_not_exists(pk)")}); err != nil {
			t.Fatal(err)
		}
		cleanup = append(cleanup, struct{ table, sk string }{seed.table, seed.item["sk"].(*types.AttributeValueMemberS).Value})
	}
	for _, sk := range []string{categoryKey("cat-a"), categoryKey("cat-b"), categoryKey("cat-c"), categoryKey("cat-d"), categoryKey("cat-e"), categoryNameKey("expense", "Casa"), categoryNameKey("expense", "Moradia"), categoryNameKey("expense", "ſ"), categoryNameKey("expense", "s")} {
		cleanup = append(cleanup, struct{ table, sk string }{testDataTable, sk})
	}
	for _, op := range []string{"cat-create", "cat-duplicate", "cat-case", "cat-rename", "cat-archive", "cat-reuse", "cat-long-s", "cat-s"} {
		h := sha256.Sum256([]byte(op))
		cleanup = append(cleanup, struct{ table, sk string }{testDataTable, "OP#" + hex.EncodeToString(h[:])})
	}
	period, err := repo.GetPeriod(ctx, p, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	c := domain.Defaults()[6]
	c.ID = "cat-a"
	created, err := repo.SaveCategory(ctx, p, period.Epoch, nil, c, "cat-create")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.SaveCategory(ctx, p, period.Epoch, nil, c, "cat-create"); err != nil {
		t.Fatalf("idempotent repeat: %v", err)
	}
	duplicate := c
	duplicate.ID = "cat-b"
	duplicate.Name = "cAsA"
	if _, err = repo.SaveCategory(ctx, p, period.Epoch, nil, duplicate, "cat-duplicate"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected duplicate conflict: %v", err)
	}
	c.Name = "CASA"
	changed, err := repo.SaveCategory(ctx, p, period.Epoch, &created, c, "cat-case")
	if err != nil {
		t.Fatal(err)
	}
	c.Name = "Moradia"
	renamed, err := repo.SaveCategory(ctx, p, period.Epoch, &changed, c, "cat-rename")
	if err != nil {
		t.Fatal(err)
	}
	archived, err := repo.ArchiveCategory(ctx, p, renamed, "cat-archive")
	if err != nil || !archived.Category.Archived {
		t.Fatalf("archive: %+v %v", archived, err)
	}
	got, err := repo.GetCategory(ctx, p, c.ID)
	if err != nil || !got.Category.Archived || got.Category.Name != "Moradia" {
		t.Fatalf("archived history: %+v %v", got, err)
	}
	c.ID = "cat-c"
	if _, err = repo.SaveCategory(ctx, p, period.Epoch, nil, c, "cat-reuse"); err != nil {
		t.Fatalf("reuse archived name: %v", err)
	}
	c.ID, c.Name = "cat-d", "ſ"
	if _, err = repo.SaveCategory(ctx, p, period.Epoch, nil, c, "cat-long-s"); err != nil {
		t.Fatal(err)
	}
	c.ID, c.Name = "cat-e", "s"
	if _, err = repo.SaveCategory(ctx, p, period.Epoch, nil, c, "cat-s"); err != nil {
		t.Fatalf("distinct lowercase name: %v", err)
	}
}

func TestIntegrationEntryOccurrence(t *testing.T) {
	client := integrationClient(t)
	repo, err := New(client, testDataTable, testIdentityTable)
	if err != nil {
		t.Fatal(err)
	}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	p := Principal{Issuer: "rui-integration-test", Subject: hex.EncodeToString(random[:])}
	pk, _ := principalKey(p)
	t.Logf("synthetic partition for cleanup: %s", pk)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	var cleanup []struct{ table, sk string }
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, target := range cleanup {
			if _, e := client.DeleteItem(cleanupCtx, &dynamodb.DeleteItemInput{TableName: aws.String(target.table), Key: key(pk, target.sk)}); e != nil {
				t.Errorf("cleanup of synthetic record failed: %v", e)
			}
		}
		verifySyntheticCleanup(t, client, pk)
	})
	identity := key(pk, "IDENTITY")
	identity["state"] = s("ACTIVE")
	meta := key(pk, "META")
	meta["state"] = s("ACTIVE")
	meta["revision"] = n(1)
	for _, seed := range []struct {
		table string
		item  map[string]types.AttributeValue
	}{{testIdentityTable, identity}, {testDataTable, meta}} {
		if _, err = client.PutItem(ctx, &dynamodb.PutItemInput{TableName: aws.String(seed.table), Item: seed.item, ConditionExpression: aws.String("attribute_not_exists(pk)")}); err != nil {
			t.Fatal(err)
		}
		cleanup = append(cleanup, struct{ table, sk string }{seed.table, seed.item["sk"].(*types.AttributeValueMemberS).Value})
	}
	for _, sk := range []string{categoryKey("cat-home"), categoryNameKey("expense", "Casa"), entryKey("rent"), entryKey("new-rent"), occurrenceKey("rent", "2026-12"), ruleKey("rent", 1), ruleKey("rent", 2), ruleKey("rent", 3), "PERIOD#2026-12"} {
		cleanup = append(cleanup, struct{ table, sk string }{testDataTable, sk})
	}
	for _, op := range []string{"category", "entry", "mark", "mark-stale", "short", "extend", "exclude", "mark-after-exclude", "archive", "new-entry", "existing-entry", "delete-entry", "recreate-entry", "mark-after-delete", "snapshot-change"} {
		h := sha256.Sum256([]byte(op))
		cleanup = append(cleanup, struct{ table, sk string }{testDataTable, "OP#" + hex.EncodeToString(h[:])})
	}
	period, err := repo.GetPeriod(ctx, p, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	epoch := period.Epoch
	category := domain.Defaults()[6]
	category.ID = "cat-home"
	categoryVersion, err := repo.SaveCategory(ctx, p, epoch, nil, category, "category")
	if err != nil {
		t.Fatal(err)
	}
	entry := domain.Entry{ID: "rent", Name: "Aluguel", Kind: "expense", Amount: 150000, Frequency: "monthly", Start: "2026-01", CategoryID: category.ID}
	created, err := repo.SaveEntry(ctx, p, epoch, nil, entry, "entry")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.SaveEntry(ctx, p, epoch, nil, entry, "entry"); err != nil {
		t.Fatalf("idempotency: %v", err)
	}
	empty, err := repo.GetOccurrence(ctx, p, entry.ID, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	marked, err := repo.ChangeOccurrence(ctx, p, empty, Mark, "mark")
	if err != nil || !marked.State.Marked {
		t.Fatalf("mark: %+v %v", marked, err)
	}
	if _, err = repo.ChangeOccurrence(ctx, p, empty, Mark, "mark-stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale mark: %v", err)
	}
	entry.End = "2026-06"
	short, err := repo.SaveEntry(ctx, p, epoch, &created, entry, "short")
	if err != nil {
		t.Fatal(err)
	}
	entry.End = "2026-12"
	extended, err := repo.SaveEntry(ctx, p, epoch, &short, entry, "extend")
	if err != nil {
		t.Fatal(err)
	}
	occ, err := repo.GetOccurrence(ctx, p, entry.ID, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	hooked := &queryHookClient{Client: client, hook: func(hookCtx context.Context) error {
		custom := domain.Period{From: "2026-12-01", To: "2026-12-31"}
		_, err := repo.PutPeriod(hookCtx, p, "2026-12", epoch, 0, &custom, "snapshot-change")
		return err
	}}
	hookedRepo, err := New(hooked, testDataTable, testIdentityTable)
	if err != nil {
		t.Fatal(err)
	}
	partial, err := hookedRepo.readSnapshot(ctx, p, 40, 100, 2)
	if !errors.Is(err, ErrReadChanged) || partial != nil {
		t.Fatalf("paginated concurrent change: %+v %v", partial, err)
	}
	snapshot, err := repo.readSnapshot(ctx, p, 40, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	var rules []domain.SeriesRule
	for _, item := range snapshot.Items {
		sk, ok := item["sk"].(*types.AttributeValueMemberS)
		if !ok || !strings.HasPrefix(sk.Value, "RULE#"+entryHash(entry.ID)+"#") {
			continue
		}
		var rule domain.SeriesRule
		if err = attributevalue.Unmarshal(item["rule"], &rule); err != nil {
			t.Fatal(err)
		}
		rules = append(rules, rule)
	}
	sort.Slice(rules, func(i, j int) bool { return rules[i].Sequence < rules[j].Sequence })
	current := domain.SeriesRule{Sequence: extended.RuleSequence, Kind: entry.Kind, Frequency: entry.Frequency, Start: entry.Start, End: entry.End}
	valid, err := domain.EffectiveMark("2026-12", current, extended.ExclusionEpoch, occ.State, rules)
	if err != nil || valid {
		t.Fatalf("mark resurrected: %v %v", valid, err)
	}
	data, err := ExportV1(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var exported struct {
		Version    int               `json:"version"`
		Entries    []domain.Entry    `json:"entries"`
		Categories []domain.Category `json:"categories"`
	}
	if err = json.Unmarshal(data, &exported); err != nil || exported.Version != 1 || len(exported.Entries) != 1 || exported.Entries[0].Marked("2026-12") {
		t.Fatalf("v1 export before exclusion: %+v %v", exported, err)
	}
	excluded, err := repo.ChangeOccurrence(ctx, p, occ, Exclude, "exclude")
	if err != nil || !excluded.State.Excluded || excluded.State.Marked {
		t.Fatalf("exclude: %+v %v", excluded, err)
	}
	if _, err = repo.ChangeOccurrence(ctx, p, occ, Mark, "mark-after-exclude"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale occurrence: %v", err)
	}
	if _, err = repo.ArchiveCategory(ctx, p, categoryVersion, "archive"); err != nil {
		t.Fatal(err)
	}
	snapshot, err = repo.ReadSnapshot(ctx, p, 40, 100)
	if err != nil {
		t.Fatal(err)
	}
	data, err = ExportV1(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &exported); err != nil || len(exported.Entries) != 1 || len(exported.Entries[0].ExcludedMonths) != 1 || exported.Entries[0].ExcludedMonths[0] != "2026-12" || len(exported.Categories) != 1 || !exported.Categories[0].Archived {
		t.Fatalf("v1 export after exclusion: %+v %v", exported, err)
	}
	newEntry := entry
	newEntry.ID = "new-rent"
	if _, err = repo.SaveEntry(ctx, p, epoch, nil, newEntry, "new-entry"); !errors.Is(err, ErrConflict) {
		t.Fatalf("new archived reference: %v", err)
	}
	entry.Amount = 160000
	updated, err := repo.SaveEntry(ctx, p, epoch, &extended, entry, "existing-entry")
	if err != nil {
		t.Fatalf("keep archived reference: %v", err)
	}
	deleted, err := repo.DeleteEntry(ctx, p, updated, "delete-entry")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.GetEntry(ctx, p, entry.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("deleted entry: %v", err)
	}
	if _, err = repo.GetOccurrence(ctx, p, entry.ID, "2026-12"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("deleted occurrence: %v", err)
	}
	if _, err = repo.SaveEntry(ctx, p, epoch, nil, entry, "recreate-entry"); !errors.Is(err, ErrConflict) {
		t.Fatalf("reuse of deleted entry ID: %v", err)
	}
	if _, err = repo.ChangeOccurrence(ctx, p, occ, Mark, "mark-after-delete"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale mark after delete: %v", err)
	}
	removed := 0
	done := false
	for attempt := 0; attempt < 12; attempt++ {
		result, err := repo.CleanupDeletedEntry(ctx, p, deleted, 1)
		if errors.Is(err, ErrRetryable) || errors.Is(err, ErrOutcomeUnknown) {
			continue
		}
		if err != nil {
			t.Fatalf("child cleanup: %v", err)
		}
		removed += result.Deleted
		if result.Done {
			done = true
			break
		}
	}
	if !done || removed != 4 {
		t.Fatalf("child cleanup incomplete: done=%v removed=%d", done, removed)
	}
	if _, err = repo.SaveEntry(ctx, p, epoch, nil, entry, "recreate-entry"); !errors.Is(err, ErrConflict) {
		t.Fatalf("entry ID reused after cleanup: %v", err)
	}
}

func TestIntegrationIsolationAndConcurrentOccurrence(t *testing.T) {
	client := integrationClient(t)
	repo, err := New(client, testDataTable, testIdentityTable)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	type target struct{ table, pk, sk string }
	var cleanup []target
	var partitions []string
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, target := range cleanup {
			if _, e := client.DeleteItem(cleanupCtx, &dynamodb.DeleteItemInput{TableName: aws.String(target.table), Key: key(target.pk, target.sk)}); e != nil {
				t.Errorf("cleanup of synthetic record failed: %v", e)
			}
		}
		for _, pk := range partitions {
			verifySyntheticCleanup(t, client, pk)
		}
	})
	principals := make([]Principal, 2)
	for i := range principals {
		var random [16]byte
		if _, err = rand.Read(random[:]); err != nil {
			t.Fatal(err)
		}
		principals[i] = Principal{Issuer: "rui-integration-test", Subject: hex.EncodeToString(random[:])}
		pk, _ := principalKey(principals[i])
		partitions = append(partitions, pk)
		t.Logf("synthetic partition for cleanup: %s", pk)
		identity := key(pk, "IDENTITY")
		identity["state"] = s("ACTIVE")
		meta := key(pk, "META")
		meta["state"] = s("ACTIVE")
		meta["revision"] = n(1)
		for _, seed := range []struct {
			table string
			item  map[string]types.AttributeValue
		}{{testIdentityTable, identity}, {testDataTable, meta}} {
			if _, err = client.PutItem(ctx, &dynamodb.PutItemInput{TableName: aws.String(seed.table), Item: seed.item, ConditionExpression: aws.String("attribute_not_exists(pk)")}); err != nil {
				t.Fatal(err)
			}
			cleanup = append(cleanup, target{seed.table, pk, seed.item["sk"].(*types.AttributeValueMemberS).Value})
		}
		for _, sk := range []string{categoryKey("same-category"), categoryNameKey("expense", "Casa"), entryKey("same-entry"), occurrenceKey("same-entry", "2026-12"), ruleKey("same-entry", 1)} {
			cleanup = append(cleanup, target{testDataTable, pk, sk})
		}
		for _, op := range []string{"category", "entry", "cross-write", "mark-race", "exclude-race"} {
			h := sha256.Sum256([]byte(op))
			cleanup = append(cleanup, target{testDataTable, pk, "OP#" + hex.EncodeToString(h[:])})
		}
	}
	var entries [2]EntryVersion
	for i, p := range principals {
		period, err := repo.GetPeriod(ctx, p, "2026-12")
		if err != nil {
			t.Fatal(err)
		}
		category := domain.Defaults()[6]
		category.ID = "same-category"
		if _, err = repo.SaveCategory(ctx, p, period.Epoch, nil, category, "category"); err != nil {
			t.Fatal(err)
		}
		entry := domain.Entry{ID: "same-entry", Name: "Teste", Kind: "expense", Amount: int64(100 + i*100), Frequency: "monthly", Start: "2026-01", CategoryID: category.ID}
		entries[i], err = repo.SaveEntry(ctx, p, period.Epoch, nil, entry, "entry")
		if err != nil {
			t.Fatal(err)
		}
	}
	for i, p := range principals {
		got, err := repo.GetEntry(ctx, p, "same-entry")
		if err != nil || got.Entry.Amount != int64(100+i*100) {
			t.Fatalf("user isolation: %+v %v", got, err)
		}
	}
	modified := entries[1].Entry
	modified.Amount = 999
	if _, err = repo.SaveEntry(ctx, principals[1], entries[1].Epoch, &entries[0], modified, "cross-write"); !errors.Is(err, ErrConflict) {
		t.Fatalf("cross-user prior version: %v", err)
	}
	prior, err := repo.GetOccurrence(ctx, principals[0], "same-entry", "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, action := range []OccurrenceAction{Mark, Exclude} {
		wg.Add(1)
		go func(action OccurrenceAction) {
			defer wg.Done()
			op := string(action) + "-race"
			var result error
			for attempt := 0; attempt < 5; attempt++ {
				_, result = repo.ChangeOccurrence(ctx, principals[0], prior, action, op)
				if !errors.Is(result, ErrRetryable) && !errors.Is(result, ErrOutcomeUnknown) {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			results <- result
		}(action)
	}
	wg.Wait()
	close(results)
	successes, conflicts := 0, 0
	for result := range results {
		if result == nil {
			successes++
		} else if errors.Is(result, ErrConflict) {
			conflicts++
		} else {
			t.Fatalf("concurrent write: %v", result)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("expected one success and one conflict: %d, %d", successes, conflicts)
	}
	got, err := repo.GetOccurrence(ctx, principals[0], "same-entry", "2026-12")
	if err != nil || got.State.Excluded && got.State.Marked {
		t.Fatalf("inconsistent occurrence: %+v %v", got, err)
	}
	other, err := repo.GetOccurrence(ctx, principals[1], "same-entry", "2026-12")
	if err != nil || other.Revision != 0 || other.State.Marked || other.State.Excluded {
		t.Fatalf("other user occurrence changed: %+v %v", other, err)
	}
}

func TestIntegrationInitializeAccount(t *testing.T) {
	client := integrationClient(t)
	repo, err := New(client, testDataTable, testIdentityTable)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	p := Principal{Issuer: "rui-integration-test", Subject: hex.EncodeToString(random[:])}
	pk, _ := principalKey(p)
	t.Logf("synthetic partition for cleanup: %s", pk)
	initialized := false
	t.Cleanup(func() {
		if !initialized {
			t.Log("initialization not confirmed; inspect synthetic partition if outcome was unknown")
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		type target struct{ table, sk string }
		cleanup := []target{{testIdentityTable, "IDENTITY"}, {testDataTable, "META"}}
		for _, category := range domain.Defaults() {
			cleanup = append(cleanup, target{testDataTable, categoryKey(category.ID)}, target{testDataTable, categoryNameKey(category.Kind, category.Name)})
		}
		for _, op := range []string{"initialize", "another"} {
			h := sha256.Sum256([]byte(op))
			cleanup = append(cleanup, target{testDataTable, "OP#" + hex.EncodeToString(h[:])})
		}
		for _, target := range cleanup {
			if _, e := client.DeleteItem(cleanupCtx, &dynamodb.DeleteItemInput{TableName: aws.String(target.table), Key: key(pk, target.sk)}); e != nil {
				t.Errorf("cleanup synthetic record: %v", e)
			}
		}
		verifySyntheticCleanup(t, client, pk)
	})
	epochItem, err := client.GetItem(ctx, &dynamodb.GetItemInput{TableName: aws.String(testIdentityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConsistentRead: aws.Bool(true)})
	if err != nil {
		t.Fatal(err)
	}
	epoch, ok := epochItem.Item["epoch"].(*types.AttributeValueMemberS)
	if !ok || epoch.Value == "" {
		t.Fatal("missing restoration epoch")
	}
	if err = repo.InitializeAccount(ctx, p, epoch.Value, "initialize"); err != nil {
		t.Fatal(err)
	}
	initialized = true
	if err = repo.InitializeAccount(ctx, p, epoch.Value, "initialize"); err != nil {
		t.Fatalf("idempotent initialization: %v", err)
	}
	if err = repo.InitializeAccount(ctx, p, epoch.Value, "another"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate initialization: %v", err)
	}
	for _, category := range domain.Defaults() {
		got, err := repo.GetCategory(ctx, p, category.ID)
		if err != nil || got.Category != category || got.Revision != 1 {
			t.Fatalf("default category: %+v %v", got, err)
		}
	}
	_, err = client.UpdateItem(ctx, &dynamodb.UpdateItemInput{TableName: aws.String(testIdentityTable), Key: key(pk, "IDENTITY"), UpdateExpression: aws.String("SET #state = :deleting"), ConditionExpression: aws.String("#state = :active"), ExpressionAttributeNames: map[string]string{"#state": "state"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": s("ACTIVE"), ":deleting": s("DELETING")}})
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.InitializeAccount(ctx, p, epoch.Value, "initialize"); !errors.Is(err, ErrConflict) {
		t.Fatalf("deleted identity reactivated: %v", err)
	}
}

func TestIntegrationFinancialAccountDeletion(t *testing.T) {
	client := integrationClient(t)
	repo, err := New(client, testDataTable, testIdentityTable)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	p := Principal{Issuer: "rui-integration-test", Subject: hex.EncodeToString(random[:])}
	pk, _ := principalKey(p)
	t.Logf("synthetic partition for cleanup: %s", pk)
	initialized := false
	t.Cleanup(func() {
		if !initialized {
			t.Log("initialization not confirmed; inspect synthetic partition if outcome was unknown")
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		type target struct{ table, sk string }
		cleanup := []target{{testIdentityTable, "IDENTITY"}, {testDataTable, "META"}, {testDataTable, "PERIOD#2026-12"}, {testDataTable, categoryNameKey("expense", "Moradia")}}
		for _, category := range domain.Defaults() {
			cleanup = append(cleanup, target{testDataTable, categoryKey(category.ID)}, target{testDataTable, categoryNameKey(category.Kind, category.Name)})
		}
		for _, op := range []string{"initialize", "again", "blocked-category", "blocked-period"} {
			h := sha256.Sum256([]byte(op))
			cleanup = append(cleanup, target{testDataTable, "OP#" + hex.EncodeToString(h[:])})
		}
		for _, target := range cleanup {
			if _, e := client.DeleteItem(cleanupCtx, &dynamodb.DeleteItemInput{TableName: aws.String(target.table), Key: key(pk, target.sk)}); e != nil {
				t.Errorf("cleanup synthetic record: %v", e)
			}
		}
		verifySyntheticCleanup(t, client, pk)
	})
	epochItem, err := client.GetItem(ctx, &dynamodb.GetItemInput{TableName: aws.String(testIdentityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConsistentRead: aws.Bool(true)})
	if err != nil {
		t.Fatal(err)
	}
	epoch, ok := epochItem.Item["epoch"].(*types.AttributeValueMemberS)
	if !ok || epoch.Value == "" {
		t.Fatal("missing restoration epoch")
	}
	if err = repo.InitializeAccount(ctx, p, epoch.Value, "initialize"); err != nil {
		t.Fatal(err)
	}
	initialized = true
	before, err := repo.GetCategory(ctx, p, "home")
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.BeginAccountDeletion(ctx, p, epoch.Value, "delete-fictitious"); err != nil {
		t.Fatal(err)
	}
	if err = repo.BeginAccountDeletion(ctx, p, epoch.Value, "delete-fictitious"); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.GetCategory(ctx, p, "home"); !errors.Is(err, ErrConflict) {
		t.Fatalf("blocked account read: %v", err)
	}
	changed := before.Category
	changed.Name = "Moradia"
	if _, err = repo.SaveCategory(ctx, p, epoch.Value, &before, changed, "blocked-category"); !errors.Is(err, ErrConflict) {
		t.Fatalf("blocked account write: %v", err)
	}
	custom := domain.Period{From: "2026-12-01", To: "2026-12-31"}
	if _, err = repo.PutPeriod(ctx, p, "2026-12", epoch.Value, 0, &custom, "blocked-period"); !errors.Is(err, ErrConflict) {
		t.Fatalf("blocked period write: %v", err)
	}
	done := false
	for i := 0; i < 20; i++ {
		result, err := repo.DeleteFinancialBatch(ctx, p, epoch.Value, "delete-fictitious", 2)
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
	identity, err := client.GetItem(ctx, &dynamodb.GetItemInput{TableName: aws.String(testIdentityTable), Key: key(pk, "IDENTITY"), ConsistentRead: aws.Bool(true)})
	if err != nil {
		t.Fatal(err)
	}
	state, ok := identity.Item["state"].(*types.AttributeValueMemberS)
	flag, flagOK := identity.Item["financialDataRemoved"].(*types.AttributeValueMemberBOOL)
	if !ok || state.Value != "DELETING" || !flagOK || !flag.Value {
		t.Fatal("missing durable pending-deletion marker")
	}
	if err = repo.BeginAccountDeletion(ctx, p, epoch.Value, "delete-fictitious"); err != nil {
		t.Fatal(err)
	}
	if err = repo.InitializeAccount(ctx, p, epoch.Value, "again"); !errors.Is(err, ErrConflict) {
		t.Fatalf("deleted identity reactivated: %v", err)
	}
}
