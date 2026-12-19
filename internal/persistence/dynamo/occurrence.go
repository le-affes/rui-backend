package dynamo

import (
	"context"
	"errors"
	"math"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"rui/internal/domain"
)

type OccurrenceVersion struct {
	Entry    EntryVersion
	Month    domain.Month
	State    domain.OccurrenceState
	Revision int64
	Epoch    string
}

type storedOccurrence struct {
	EntryID  string                 `dynamodbav:"entryId"`
	Month    domain.Month           `dynamodbav:"month"`
	State    domain.OccurrenceState `dynamodbav:"state"`
	Revision int64                  `dynamodbav:"revision"`
}

func occurrenceKey(id string, month domain.Month) string {
	return "OCC#" + entryHash(id) + "#" + string(month)
}

// GetOccurrence atomically reads the parent, occurrence and account guards.
// State.Marked is the stored mark; its effective value also requires all later
// rules and must be evaluated with domain.EffectiveMark on a consistent view.
func (r *Repository) GetOccurrence(ctx context.Context, p Principal, entryID string, month domain.Month) (OccurrenceVersion, error) {
	pk, err := principalKey(p)
	if err != nil || entryID == "" || !utf8.ValidString(entryID) || !month.Valid() {
		return OccurrenceVersion{}, ErrInvalid
	}
	out, err := r.client.TransactGetItems(ctx, &dynamodb.TransactGetItemsInput{TransactItems: []types.TransactGetItem{
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, "META")}},
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, entryKey(entryID))}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, occurrenceKey(entryID, month))}},
	}})
	if err != nil {
		return OccurrenceVersion{}, err
	}
	if len(out.Responses) != 5 {
		return OccurrenceVersion{}, errors.New("incomplete occurrence response")
	}
	for _, i := range []int{0, 1} {
		state, ok := out.Responses[i].Item["state"].(*types.AttributeValueMemberS)
		if !ok || state.Value != "ACTIVE" {
			return OccurrenceVersion{}, ErrConflict
		}
	}
	epoch, ok := out.Responses[2].Item["epoch"].(*types.AttributeValueMemberS)
	if !ok || epoch.Value == "" {
		return OccurrenceVersion{}, errors.New("missing restoration epoch")
	}
	if len(out.Responses[3].Item) == 0 {
		return OccurrenceVersion{}, domain.ErrNotFound
	}
	var entry EntryVersion
	if err := attributevalue.UnmarshalMap(out.Responses[3].Item, &entry); err != nil {
		return OccurrenceVersion{}, err
	}
	if entry.Entry.ID != entryID || !validStoredEntry(entry.Entry) || entry.Revision <= 0 || entry.RuleSequence < 0 || entry.ExclusionEpoch <= 0 {
		return OccurrenceVersion{}, errors.New("invalid stored entry")
	}
	if entry.Deleted {
		return OccurrenceVersion{}, domain.ErrNotFound
	}
	entry.Epoch = epoch.Value
	result := OccurrenceVersion{Entry: entry, Month: month, Epoch: epoch.Value}
	if len(out.Responses[4].Item) == 0 {
		return result, nil
	}
	var occurrence storedOccurrence
	if err := attributevalue.UnmarshalMap(out.Responses[4].Item, &occurrence); err != nil {
		return OccurrenceVersion{}, err
	}
	if occurrence.EntryID != entryID || occurrence.Month != month || occurrence.Revision <= 0 || occurrence.State.ExclusionEpoch < 0 || occurrence.State.MarkedAt < 0 || occurrence.State.MarkedAt > entry.RuleSequence || occurrence.State.Marked && occurrence.State.MarkedKind != "income" && occurrence.State.MarkedKind != "expense" {
		return OccurrenceVersion{}, errors.New("invalid stored occurrence")
	}
	result.State = occurrence.State
	result.Revision = occurrence.Revision
	return result, nil
}

type OccurrenceAction string

const (
	Mark    OccurrenceAction = "mark"
	Unmark  OccurrenceAction = "unmark"
	Exclude OccurrenceAction = "exclude"
)

// ChangeOccurrence checks both the exact parent and the previous occurrence in
// the transaction, so a stale or fabricated prior value cannot undo exclusion.
func (r *Repository) ChangeOccurrence(ctx context.Context, p Principal, previous OccurrenceVersion, action OccurrenceAction, opID string) (OccurrenceVersion, error) {
	pk, err := principalKey(p)
	e := previous.Entry
	if err != nil || previous.Epoch == "" || e.Epoch != previous.Epoch || e.Deleted || !previous.Month.Valid() || !validStoredEntry(e.Entry) || e.Revision <= 0 || e.RuleSequence < 0 || e.ExclusionEpoch <= 0 || previous.Revision < 0 || previous.Revision == math.MaxInt64 || (action != Mark && action != Unmark && action != Exclude) {
		return OccurrenceVersion{}, ErrInvalid
	}
	if previous.State.ExclusionEpoch < 0 || previous.State.MarkedAt < 0 || previous.State.MarkedAt > e.RuleSequence || previous.State.Marked && previous.State.MarkedKind != "income" && previous.State.MarkedKind != "expense" {
		return OccurrenceVersion{}, ErrInvalid
	}
	if previous.Revision == 0 && previous.State != (domain.OccurrenceState{}) {
		return OccurrenceVersion{}, ErrInvalid
	}
	if !e.Entry.Active(previous.Month) || previous.State.Excluded && previous.State.ExclusionEpoch == e.ExclusionEpoch {
		return OccurrenceVersion{}, domain.ErrNotFound
	}
	if action == Exclude && e.Entry.Frequency != "monthly" {
		return OccurrenceVersion{}, ErrInvalid
	}
	result := previous
	result.Revision++
	switch action {
	case Mark:
		result.State = domain.OccurrenceState{Marked: true, MarkedKind: e.Entry.Kind, MarkedAt: e.RuleSequence}
	case Unmark:
		result.State = domain.OccurrenceState{}
	case Exclude:
		result.State = domain.OccurrenceState{Excluded: true, ExclusionEpoch: e.ExclusionEpoch}
	}
	stored := storedOccurrence{EntryID: e.Entry.ID, Month: previous.Month, State: result.State, Revision: result.Revision}
	item, err := attributevalue.MarshalMap(stored)
	if err != nil {
		return OccurrenceVersion{}, err
	}
	item["pk"], item["sk"] = s(pk), s(occurrenceKey(e.Entry.ID, previous.Month))
	condition := "attribute_not_exists(pk)"
	var names map[string]string
	var values map[string]types.AttributeValue
	if previous.Revision > 0 {
		oldState, err := attributevalue.Marshal(previous.State)
		if err != nil {
			return OccurrenceVersion{}, err
		}
		condition = "#rev = :rev AND #state = :state AND #id = :id AND #month = :month"
		names = map[string]string{"#rev": "revision", "#state": "state", "#id": "entryId", "#month": "month"}
		values = map[string]types.AttributeValue{":rev": n(previous.Revision), ":state": oldState, ":id": s(e.Entry.ID), ":month": s(string(previous.Month))}
	}
	oldEntry, err := attributevalue.Marshal(e.Entry)
	if err != nil {
		return OccurrenceVersion{}, err
	}
	writes := []types.TransactWriteItem{
		{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.table), Key: key(pk, entryKey(e.Entry.ID)), ConditionExpression: aws.String("#rev = :rev AND #entry = :entry AND #rule = :rule AND #exclusion = :exclusion AND (attribute_not_exists(#deleted) OR #deleted = :false)"), ExpressionAttributeNames: map[string]string{"#rev": "revision", "#entry": "entry", "#rule": "ruleSequence", "#exclusion": "exclusionEpoch", "#deleted": "deleted"}, ExpressionAttributeValues: map[string]types.AttributeValue{":rev": n(e.Revision), ":entry": oldEntry, ":rule": n(e.RuleSequence), ":exclusion": n(e.ExclusionEpoch), ":false": &types.AttributeValueMemberBOOL{Value: false}}}},
		{Put: &types.Put{TableName: aws.String(r.table), Item: item, ConditionExpression: aws.String(condition), ExpressionAttributeNames: names, ExpressionAttributeValues: values}},
	}
	err = r.mutate(ctx, p, previous.Epoch, opID, "change-occurrence", struct {
		Previous OccurrenceVersion
		Action   OccurrenceAction
	}{previous, action}, result.Revision, writes)
	if err != nil {
		return OccurrenceVersion{}, err
	}
	return result, nil
}
