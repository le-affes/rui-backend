package dynamo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type CleanupResult struct {
	Deleted int
	Done    bool
}

// CleanupDeletedEntry removes at most maxItems hidden OCC/RULE records. The
// caller repeats until Done. The series tombstone itself is never removed.
// A timed-out batch can safely be retried: child deletions are idempotent and
// the tombstone prevents any new child from being created through this store.
func (r *Repository) CleanupDeletedEntry(ctx context.Context, p Principal, deleted EntryVersion, maxItems int) (CleanupResult, error) {
	pk, err := principalKey(p)
	if err != nil || deleted.Epoch == "" || !deleted.Deleted || !validStoredEntry(deleted.Entry) || deleted.Revision <= 0 || deleted.RuleSequence < 0 || deleted.ExclusionEpoch <= 0 || maxItems < 1 || maxItems > 90 {
		return CleanupResult{}, ErrInvalid
	}
	verify := func() error {
		epoch, item, err := r.guardedItem(ctx, pk, entryKey(deleted.Entry.ID))
		if err != nil {
			return err
		}
		if epoch != deleted.Epoch || len(item) == 0 {
			return ErrConflict
		}
		var current EntryVersion
		if err = attributevalue.UnmarshalMap(item, &current); err != nil {
			return err
		}
		if !current.Deleted || !reflect.DeepEqual(current.Entry, deleted.Entry) || current.Revision != deleted.Revision || current.RuleSequence != deleted.RuleSequence || current.ExclusionEpoch != deleted.ExclusionEpoch {
			return ErrConflict
		}
		return nil
	}
	if err = verify(); err != nil {
		return CleanupResult{}, err
	}
	prefixes := []string{"OCC#" + entryHash(deleted.Entry.ID) + "#", "RULE#" + entryHash(deleted.Entry.ID) + "#"}
	var keys []string
	for _, prefix := range prefixes {
		remaining := maxItems - len(keys)
		if remaining == 0 {
			break
		}
		out, err := r.client.Query(ctx, &dynamodb.QueryInput{TableName: aws.String(r.table), KeyConditionExpression: aws.String("pk = :pk AND begins_with(sk, :prefix)"), ExpressionAttributeValues: map[string]types.AttributeValue{":pk": s(pk), ":prefix": s(prefix)}, ConsistentRead: aws.Bool(true), Limit: aws.Int32(int32(remaining))})
		if err != nil {
			return CleanupResult{}, err
		}
		if len(out.Items) == 0 && len(out.LastEvaluatedKey) > 0 {
			return CleanupResult{}, ErrReadLimit
		}
		if len(out.Items) > remaining {
			return CleanupResult{}, errors.New("cleanup query exceeded limit")
		}
		for _, item := range out.Items {
			itemPK, ok := item["pk"].(*types.AttributeValueMemberS)
			sk, okSK := item["sk"].(*types.AttributeValueMemberS)
			if !ok || !okSK || itemPK.Value != pk || !strings.HasPrefix(sk.Value, prefix) {
				return CleanupResult{}, errors.New("invalid cleanup key")
			}
			keys = append(keys, sk.Value)
		}
	}
	if len(keys) == 0 {
		if err = verify(); err != nil {
			return CleanupResult{}, err
		}
		return CleanupResult{Done: true}, nil
	}
	parentEntry, err := attributevalue.Marshal(deleted.Entry)
	if err != nil {
		return CleanupResult{}, err
	}
	items := []types.TransactWriteItem{
		{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY"), ConditionExpression: aws.String("#state = :active"), ExpressionAttributeNames: map[string]string{"#state": "state"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": s("ACTIVE")}}},
		{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConditionExpression: aws.String("#epoch = :epoch"), ExpressionAttributeNames: map[string]string{"#epoch": "epoch"}, ExpressionAttributeValues: map[string]types.AttributeValue{":epoch": s(deleted.Epoch)}}},
		{Update: &types.Update{TableName: aws.String(r.table), Key: key(pk, "META"), UpdateExpression: aws.String("SET #revision = #revision + :one"), ConditionExpression: aws.String("#state = :active AND attribute_exists(#revision)"), ExpressionAttributeNames: map[string]string{"#state": "state", "#revision": "revision"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": s("ACTIVE"), ":one": n(1)}}},
		{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.table), Key: key(pk, entryKey(deleted.Entry.ID)), ConditionExpression: aws.String("#rev = :rev AND #entry = :entry AND #rule = :rule AND #exclusion = :exclusion AND #deleted = :true"), ExpressionAttributeNames: map[string]string{"#rev": "revision", "#entry": "entry", "#rule": "ruleSequence", "#exclusion": "exclusionEpoch", "#deleted": "deleted"}, ExpressionAttributeValues: map[string]types.AttributeValue{":rev": n(deleted.Revision), ":entry": parentEntry, ":rule": n(deleted.RuleSequence), ":exclusion": n(deleted.ExclusionEpoch), ":true": &types.AttributeValueMemberBOOL{Value: true}}}},
	}
	for _, sk := range keys {
		items = append(items, types.TransactWriteItem{Delete: &types.Delete{TableName: aws.String(r.table), Key: key(pk, sk)}})
	}
	encoded, _ := json.Marshal(struct {
		PK       string
		Epoch    string
		Revision int64
		Keys     []string
	}{pk, deleted.Epoch, deleted.Revision, keys})
	digest := sha256.Sum256(encoded)
	token := hex.EncodeToString(digest[:16])
	_, err = r.client.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items, ClientRequestToken: aws.String(token)})
	if err != nil {
		var canceled *types.TransactionCanceledException
		if errors.As(err, &canceled) {
			for _, reason := range canceled.CancellationReasons {
				if aws.ToString(reason.Code) == "ConditionalCheckFailed" {
					return CleanupResult{}, ErrConflict
				}
			}
			for _, reason := range canceled.CancellationReasons {
				if aws.ToString(reason.Code) == "TransactionConflict" {
					return CleanupResult{}, ErrRetryable
				}
			}
		}
		return CleanupResult{}, fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
	}
	return CleanupResult{Deleted: len(keys)}, nil
}
