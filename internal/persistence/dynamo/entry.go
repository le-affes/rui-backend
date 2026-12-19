package dynamo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"rui/internal/domain"
)

type EntryVersion struct {
	Entry          domain.Entry `dynamodbav:"entry"`
	Revision       int64        `dynamodbav:"revision"`
	RuleSequence   int64        `dynamodbav:"ruleSequence"`
	ExclusionEpoch int64        `dynamodbav:"exclusionEpoch"`
	Deleted        bool         `dynamodbav:"deleted"`
	Epoch          string       `dynamodbav:"-"`
}

func entryHash(id string) string          { h := sha256.Sum256([]byte(id)); return hex.EncodeToString(h[:]) }
func entryKey(id string) string           { return "ENTRY#" + entryHash(id) }
func ruleKey(id string, seq int64) string { return fmt.Sprintf("RULE#%s#%020d", entryHash(id), seq) }

func validStoredEntry(e domain.Entry) bool {
	return e.Valid() && utf8.ValidString(e.ID) && utf8.ValidString(e.Name) && utf8.ValidString(e.CategoryID) && len(e.ExcludedMonths) == 0 && len(e.PaidMonths) == 0 && len(e.ReceivedMonths) == 0
}

// GetEntry returns the series without its separate occurrence records.
func (r *Repository) GetEntry(ctx context.Context, p Principal, entryID string) (EntryVersion, error) {
	pk, err := principalKey(p)
	if err != nil || entryID == "" || !utf8.ValidString(entryID) {
		return EntryVersion{}, ErrInvalid
	}
	epoch, item, err := r.guardedItem(ctx, pk, entryKey(entryID))
	if err != nil {
		return EntryVersion{}, err
	}
	if len(item) == 0 {
		return EntryVersion{}, domain.ErrNotFound
	}
	var version EntryVersion
	if err = attributevalue.UnmarshalMap(item, &version); err != nil {
		return EntryVersion{}, err
	}
	if version.Entry.ID != entryID || !validStoredEntry(version.Entry) || version.Revision <= 0 || version.RuleSequence < 0 || version.ExclusionEpoch <= 0 {
		return EntryVersion{}, errors.New("invalid stored entry")
	}
	if version.Deleted {
		return EntryVersion{}, domain.ErrNotFound
	}
	version.Epoch = epoch
	return version, nil
}

// SaveEntry creates or edits a series. Marks and exclusions are separate and
// never overwritten by this operation. Previous is rechecked in the transaction.
func (r *Repository) SaveEntry(ctx context.Context, p Principal, epoch string, previous *EntryVersion, entry domain.Entry, opID string) (EntryVersion, error) {
	pk, err := principalKey(p)
	if err != nil || epoch == "" {
		return EntryVersion{}, ErrInvalid
	}
	if entry.CategoryID == "other-"+entry.Kind {
		entry.CategoryID = ""
	}
	if !validStoredEntry(entry) {
		return EntryVersion{}, ErrInvalid
	}
	entry.ExcludedMonths = nil
	entry.PaidMonths = nil
	entry.ReceivedMonths = nil
	result := EntryVersion{Entry: entry, Revision: 1, RuleSequence: 0, ExclusionEpoch: 1, Epoch: epoch}
	condition := "attribute_not_exists(pk)"
	var names map[string]string
	var values map[string]types.AttributeValue
	if previous != nil {
		if previous.Epoch != epoch || previous.Deleted || previous.Entry.ID != entry.ID || !validStoredEntry(previous.Entry) || previous.Revision <= 0 || previous.Revision == math.MaxInt64 || previous.RuleSequence < 0 || previous.RuleSequence == math.MaxInt64 || previous.ExclusionEpoch <= 0 {
			return EntryVersion{}, ErrInvalid
		}
		if previous.Entry.Frequency == "monthly" && entry.Frequency == "once" && previous.ExclusionEpoch == math.MaxInt64 {
			return EntryVersion{}, ErrInvalid
		}
		result.Revision = previous.Revision + 1
		result.RuleSequence = previous.RuleSequence + 1
		result.ExclusionEpoch = previous.ExclusionEpoch
		if previous.Entry.Frequency == "monthly" && entry.Frequency == "once" {
			result.ExclusionEpoch++
		}
		old, err := attributevalue.Marshal(previous.Entry)
		if err != nil {
			return EntryVersion{}, err
		}
		condition = "#rev = :rev AND #entry = :old AND #rule = :rule AND #exclusion = :exclusion AND (attribute_not_exists(#deleted) OR #deleted = :false)"
		names = map[string]string{"#rev": "revision", "#entry": "entry", "#rule": "ruleSequence", "#exclusion": "exclusionEpoch", "#deleted": "deleted"}
		values = map[string]types.AttributeValue{":rev": n(previous.Revision), ":old": old, ":rule": n(previous.RuleSequence), ":exclusion": n(previous.ExclusionEpoch), ":false": &types.AttributeValueMemberBOOL{Value: false}}
	}
	item, err := attributevalue.MarshalMap(result)
	if err != nil {
		return EntryVersion{}, err
	}
	item["pk"], item["sk"] = s(pk), s(entryKey(entry.ID))
	writes := []types.TransactWriteItem{{Put: &types.Put{TableName: aws.String(r.table), Item: item, ConditionExpression: aws.String(condition), ExpressionAttributeNames: names, ExpressionAttributeValues: values}}}
	if entry.CategoryID != "" {
		catNames := map[string]string{"#category": "category", "#id": "ID", "#kind": "Kind"}
		catValues := map[string]types.AttributeValue{":id": s(entry.CategoryID), ":kind": s(entry.Kind)}
		catCondition := "#category.#id = :id AND #category.#kind = :kind"
		if previous == nil || previous.Entry.CategoryID != entry.CategoryID {
			catNames["#archived"] = "Archived"
			catValues[":active"] = &types.AttributeValueMemberBOOL{Value: false}
			catCondition += " AND #category.#archived = :active"
		}
		writes = append(writes, types.TransactWriteItem{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.table), Key: key(pk, categoryKey(entry.CategoryID)), ConditionExpression: aws.String(catCondition), ExpressionAttributeNames: catNames, ExpressionAttributeValues: catValues}})
	}
	if previous != nil {
		rule := domain.SeriesRule{Sequence: result.RuleSequence, Kind: entry.Kind, Frequency: entry.Frequency, Start: entry.Start, End: entry.End}
		ruleValue, err := attributevalue.Marshal(rule)
		if err != nil {
			return EntryVersion{}, err
		}
		ruleItem := key(pk, ruleKey(entry.ID, result.RuleSequence))
		ruleItem["rule"] = ruleValue
		writes = append(writes, types.TransactWriteItem{Put: &types.Put{TableName: aws.String(r.table), Item: ruleItem, ConditionExpression: aws.String("attribute_not_exists(pk)")}})
	}
	err = r.mutate(ctx, p, epoch, opID, "save-entry", struct {
		Previous *EntryVersion
		Entry    domain.Entry
	}{previous, entry}, result.Revision, writes)
	if err != nil {
		return EntryVersion{}, err
	}
	return result, nil
}

// DeleteEntry leaves an immutable-ID tombstone. Child occurrences and rules
// are inaccessible and require a separately implemented resumable cleanup.
func (r *Repository) DeleteEntry(ctx context.Context, p Principal, previous EntryVersion, opID string) (EntryVersion, error) {
	pk, err := principalKey(p)
	if err != nil || previous.Epoch == "" || previous.Deleted || !validStoredEntry(previous.Entry) || previous.Revision <= 0 || previous.Revision == math.MaxInt64 || previous.RuleSequence < 0 || previous.ExclusionEpoch <= 0 {
		return EntryVersion{}, ErrInvalid
	}
	result := previous
	result.Revision++
	result.Deleted = true
	item, err := attributevalue.MarshalMap(result)
	if err != nil {
		return EntryVersion{}, err
	}
	item["pk"], item["sk"] = s(pk), s(entryKey(previous.Entry.ID))
	old, err := attributevalue.Marshal(previous.Entry)
	if err != nil {
		return EntryVersion{}, err
	}
	write := types.TransactWriteItem{Put: &types.Put{TableName: aws.String(r.table), Item: item, ConditionExpression: aws.String("#rev = :rev AND #entry = :old AND #rule = :rule AND #exclusion = :exclusion AND (attribute_not_exists(#deleted) OR #deleted = :false)"), ExpressionAttributeNames: map[string]string{"#rev": "revision", "#entry": "entry", "#rule": "ruleSequence", "#exclusion": "exclusionEpoch", "#deleted": "deleted"}, ExpressionAttributeValues: map[string]types.AttributeValue{":rev": n(previous.Revision), ":old": old, ":rule": n(previous.RuleSequence), ":exclusion": n(previous.ExclusionEpoch), ":false": &types.AttributeValueMemberBOOL{Value: false}}}}
	if err = r.mutate(ctx, p, previous.Epoch, opID, "delete-entry", previous, result.Revision, []types.TransactWriteItem{write}); err != nil {
		return EntryVersion{}, err
	}
	return result, nil
}
