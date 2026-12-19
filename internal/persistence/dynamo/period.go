// Package dynamo contains isolated DynamoDB persistence building blocks.
// It is not an authorization boundary: callers must authenticate the principal
// and enforce per-device session expiration before exposing these operations.
package dynamo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"rui/internal/domain"
	"rui/internal/identity"
)

var (
	ErrInvalid        = errors.New("invalid request")
	ErrConflict       = errors.New("conditional write rejected")
	ErrIdempotency    = errors.New("idempotency key already used for another request")
	ErrRetryable      = errors.New("transaction contention; retry with the same idempotency key")
	ErrOutcomeUnknown = errors.New("write outcome unknown; retry with the same idempotency key")
)

type Client interface {
	GetItem(context.Context, *dynamodb.GetItemInput, ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	TransactGetItems(context.Context, *dynamodb.TransactGetItemsInput, ...func(*dynamodb.Options)) (*dynamodb.TransactGetItemsOutput, error)
	Query(context.Context, *dynamodb.QueryInput, ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
	TransactWriteItems(context.Context, *dynamodb.TransactWriteItemsInput, ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
}

type Principal = identity.Principal

type Repository struct {
	client        Client
	table         string
	identityTable string
}

func New(client Client, table, identityTable string) (*Repository, error) {
	if client == nil || table == "" || identityTable == "" || table == identityTable {
		return nil, ErrInvalid
	}
	return &Repository{client: client, table: table, identityTable: identityTable}, nil
}

// principalKey prevents ambiguous key concatenation. The issuer and subject
// must come from verified identity claims, never request JSON.
func principalKey(p Principal) (string, error) {
	if p.Issuer == "" || p.Subject == "" {
		return "", ErrInvalid
	}
	b, _ := json.Marshal([]string{p.Issuer, p.Subject})
	h := sha256.Sum256(b)
	return "USER#" + hex.EncodeToString(h[:]), nil
}

func s(v string) types.AttributeValue { return &types.AttributeValueMemberS{Value: v} }
func n(v int64) types.AttributeValue  { return &types.AttributeValueMemberN{Value: fmt.Sprint(v)} }
func key(pk, sk string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": s(pk), "sk": s(sk)}
}

type Period struct {
	Revision  int64  `dynamodbav:"revision"`
	Epoch     string `dynamodbav:"-"`
	IsDefault bool   `dynamodbav:"isDefault"`
	From      string `dynamodbav:"from,omitempty"`
	To        string `dynamodbav:"to,omitempty"`
}

// GetPeriod returns revision zero for a never-created period. A reset is a
// retained tombstone with a positive revision, so old absence tokens stay stale.
func (r *Repository) GetPeriod(ctx context.Context, p Principal, month domain.Month) (Period, error) {
	pk, err := principalKey(p)
	if err != nil || !month.Valid() {
		return Period{}, ErrInvalid
	}
	out, err := r.client.TransactGetItems(ctx, &dynamodb.TransactGetItemsInput{TransactItems: []types.TransactGetItem{
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, "META")}},
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, "PERIOD#"+string(month))}},
	}})
	if err != nil {
		return Period{}, err
	}
	if len(out.Responses) != 4 {
		return Period{}, errors.New("incomplete period response")
	}
	for _, i := range []int{0, 1} {
		state, ok := out.Responses[i].Item["state"].(*types.AttributeValueMemberS)
		if !ok || state.Value != "ACTIVE" {
			return Period{}, ErrConflict
		}
	}
	epoch, ok := out.Responses[2].Item["epoch"].(*types.AttributeValueMemberS)
	if !ok || epoch.Value == "" {
		return Period{}, errors.New("missing restoration epoch")
	}
	if len(out.Responses[3].Item) == 0 {
		return Period{IsDefault: true, Epoch: epoch.Value}, nil
	}
	var period Period
	if err := attributevalue.UnmarshalMap(out.Responses[3].Item, &period); err != nil {
		return Period{}, err
	}
	if period.Revision <= 0 || (!period.IsDefault && !(domain.Period{From: period.From, To: period.To}).Valid()) {
		return Period{}, errors.New("invalid stored period")
	}
	period.Epoch = epoch.Value
	return period, nil
}

// PutPeriod performs one bounded transaction. expected=0 means that no period
// item existed; nil value resets the month to its default without deleting the
// version. A caller must reuse opID and the same arguments after a timeout.
func (r *Repository) PutPeriod(ctx context.Context, p Principal, month domain.Month, expectedEpoch string, expected int64, value *domain.Period, opID string) (Period, error) {
	pk, err := principalKey(p)
	if err != nil || !month.Valid() || expectedEpoch == "" || expected < 0 || expected == math.MaxInt64 || opID == "" || len(opID) > 128 || (value != nil && !value.Valid()) {
		return Period{}, ErrInvalid
	}
	period := Period{Revision: expected + 1, Epoch: expectedEpoch, IsDefault: value == nil}
	if value != nil {
		period.From = value.From
		period.To = value.To
	}
	request, err := json.Marshal(struct {
		Operation string
		Month     domain.Month
		Epoch     string
		Expected  int64
		Value     *domain.Period
	}{"put-period", month, expectedEpoch, expected, value})
	if err != nil {
		return Period{}, err
	}
	digest := sha256.Sum256(request)
	opHash := sha256.Sum256([]byte(opID))
	opKey := "OP#" + hex.EncodeToString(opHash[:])
	item, err := attributevalue.MarshalMap(period)
	if err != nil {
		return Period{}, err
	}
	item["pk"], item["sk"] = s(pk), s("PERIOD#"+string(month))
	opItem := key(pk, opKey)
	opItem["digest"] = s(hex.EncodeToString(digest[:]))
	opItem["resultRevision"] = n(period.Revision)
	condition := "attribute_not_exists(pk)"
	var names map[string]string
	var values map[string]types.AttributeValue
	if expected > 0 {
		condition = "#revision = :expected"
		names = map[string]string{"#revision": "revision"}
		values = map[string]types.AttributeValue{":expected": n(expected)}
	}
	_, err = r.client.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: []types.TransactWriteItem{
		{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY"), ConditionExpression: aws.String("#state = :active"), ExpressionAttributeNames: map[string]string{"#state": "state"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": s("ACTIVE")}}},
		{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConditionExpression: aws.String("#epoch = :epoch"), ExpressionAttributeNames: map[string]string{"#epoch": "epoch"}, ExpressionAttributeValues: map[string]types.AttributeValue{":epoch": s(expectedEpoch)}}},
		{Update: &types.Update{TableName: aws.String(r.table), Key: key(pk, "META"), UpdateExpression: aws.String("SET #revision = #revision + :one"), ConditionExpression: aws.String("#state = :active AND attribute_exists(#revision)"), ExpressionAttributeNames: map[string]string{"#state": "state", "#revision": "revision"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": s("ACTIVE"), ":one": n(1)}}},
		{Put: &types.Put{TableName: aws.String(r.table), Item: item, ConditionExpression: aws.String(condition), ExpressionAttributeNames: names, ExpressionAttributeValues: values}},
		{Put: &types.Put{TableName: aws.String(r.table), Item: opItem, ConditionExpression: aws.String("attribute_not_exists(pk)")}},
	}})
	if err == nil {
		return period, nil
	}
	// A timed-out transaction may still commit after this read. Absence never
	// proves failure; callers must retain and reuse the original operation ID.
	stored, readErr := r.client.TransactGetItems(ctx, &dynamodb.TransactGetItemsInput{TransactItems: []types.TransactGetItem{
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, "META")}},
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, opKey)}},
	}})
	if readErr == nil && len(stored.Responses) != 4 {
		return Period{}, ErrOutcomeUnknown
	}
	if readErr == nil {
		for _, i := range []int{0, 1} {
			state, ok := stored.Responses[i].Item["state"].(*types.AttributeValueMemberS)
			if !ok || state.Value != "ACTIVE" {
				return Period{}, ErrConflict
			}
		}
		epoch, ok := stored.Responses[2].Item["epoch"].(*types.AttributeValueMemberS)
		if !ok || epoch.Value != expectedEpoch {
			return Period{}, ErrConflict
		}
	}
	if readErr == nil && len(stored.Responses[3].Item) > 0 {
		var op struct {
			Digest   string `dynamodbav:"digest"`
			Revision int64  `dynamodbav:"resultRevision"`
		}
		if e := attributevalue.UnmarshalMap(stored.Responses[3].Item, &op); e != nil {
			return Period{}, e
		}
		if op.Digest != hex.EncodeToString(digest[:]) {
			return Period{}, ErrIdempotency
		}
		if op.Revision != period.Revision {
			return Period{}, errors.New("invalid operation record")
		}
		return period, nil
	}
	var cancelled *types.TransactionCanceledException
	if readErr == nil && errors.As(err, &cancelled) {
		for _, reason := range cancelled.CancellationReasons {
			if aws.ToString(reason.Code) == "ConditionalCheckFailed" {
				return Period{}, ErrConflict
			}
		}
		for _, reason := range cancelled.CancellationReasons {
			if aws.ToString(reason.Code) == "TransactionConflict" {
				return Period{}, ErrRetryable
			}
		}
	}
	return Period{}, fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
}
