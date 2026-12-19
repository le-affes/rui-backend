package dynamo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// mutate guards the account and restore epoch, advances the global revision,
// and atomically records an idempotency result with the supplied changes.
func (r *Repository) mutate(ctx context.Context, p Principal, epoch, opID, action string, payload any, resultRevision int64, writes []types.TransactWriteItem) error {
	pk, err := principalKey(p)
	if err != nil || epoch == "" || opID == "" || len(opID) > 128 || action == "" || resultRevision <= 0 || len(writes) == 0 || len(writes) > 96 {
		return ErrInvalid
	}
	request, err := json.Marshal(struct {
		Action  string
		Epoch   string
		Payload any
	}{action, epoch, payload})
	if err != nil {
		return err
	}
	digest := sha256.Sum256(request)
	opHash := sha256.Sum256([]byte(opID))
	opKey := "OP#" + hex.EncodeToString(opHash[:])
	items := []types.TransactWriteItem{
		{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY"), ConditionExpression: aws.String("#state = :active"), ExpressionAttributeNames: map[string]string{"#state": "state"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": s("ACTIVE")}}},
		{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConditionExpression: aws.String("#epoch = :epoch"), ExpressionAttributeNames: map[string]string{"#epoch": "epoch"}, ExpressionAttributeValues: map[string]types.AttributeValue{":epoch": s(epoch)}}},
		{Update: &types.Update{TableName: aws.String(r.table), Key: key(pk, "META"), UpdateExpression: aws.String("SET #revision = #revision + :one"), ConditionExpression: aws.String("#state = :active AND attribute_exists(#revision)"), ExpressionAttributeNames: map[string]string{"#state": "state", "#revision": "revision"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": s("ACTIVE"), ":one": n(1)}}},
	}
	items = append(items, writes...)
	op := key(pk, opKey)
	op["digest"] = s(hex.EncodeToString(digest[:]))
	op["resultRevision"] = n(resultRevision)
	items = append(items, types.TransactWriteItem{Put: &types.Put{TableName: aws.String(r.table), Item: op, ConditionExpression: aws.String("attribute_not_exists(pk)")}})
	_, err = r.client.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items})
	if err == nil {
		return nil
	}
	stored, readErr := r.client.TransactGetItems(ctx, &dynamodb.TransactGetItemsInput{TransactItems: []types.TransactGetItem{
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, "META")}},
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, opKey)}},
	}})
	if readErr == nil && len(stored.Responses) != 4 {
		return ErrOutcomeUnknown
	}
	if readErr == nil {
		for _, i := range []int{0, 1} {
			state, ok := stored.Responses[i].Item["state"].(*types.AttributeValueMemberS)
			if !ok || state.Value != "ACTIVE" {
				return ErrConflict
			}
		}
		got, ok := stored.Responses[2].Item["epoch"].(*types.AttributeValueMemberS)
		if !ok || got.Value != epoch {
			return ErrConflict
		}
		if len(stored.Responses[3].Item) > 0 {
			var result struct {
				Digest   string `dynamodbav:"digest"`
				Revision int64  `dynamodbav:"resultRevision"`
			}
			if e := attributevalue.UnmarshalMap(stored.Responses[3].Item, &result); e != nil {
				return e
			}
			if result.Digest != hex.EncodeToString(digest[:]) {
				return ErrIdempotency
			}
			if result.Revision != resultRevision {
				return errors.New("invalid operation record")
			}
			return nil
		}
	}
	var cancelled *types.TransactionCanceledException
	if readErr == nil && errors.As(err, &cancelled) {
		for _, reason := range cancelled.CancellationReasons {
			if aws.ToString(reason.Code) == "ConditionalCheckFailed" {
				return ErrConflict
			}
		}
		for _, reason := range cancelled.CancellationReasons {
			if aws.ToString(reason.Code) == "TransactionConflict" {
				return ErrRetryable
			}
		}
	}
	return fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
}

// guardedItem returns one record plus its restore epoch as a transactional read.
func (r *Repository) guardedItem(ctx context.Context, pk, sk string) (string, map[string]types.AttributeValue, error) {
	out, err := r.client.TransactGetItems(ctx, &dynamodb.TransactGetItemsInput{TransactItems: []types.TransactGetItem{
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, "META")}},
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, sk)}},
	}})
	if err != nil {
		return "", nil, err
	}
	if len(out.Responses) != 4 {
		return "", nil, errors.New("incomplete guarded read")
	}
	for _, i := range []int{0, 1} {
		state, ok := out.Responses[i].Item["state"].(*types.AttributeValueMemberS)
		if !ok || state.Value != "ACTIVE" {
			return "", nil, ErrConflict
		}
	}
	epoch, ok := out.Responses[2].Item["epoch"].(*types.AttributeValueMemberS)
	if !ok || epoch.Value == "" {
		return "", nil, errors.New("missing restoration epoch")
	}
	return epoch.Value, out.Responses[3].Item, nil
}
