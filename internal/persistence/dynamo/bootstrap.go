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

	"rui/internal/domain"
)

// InitializeAccount creates a new active identity, financial metadata and the
// frontend's default categories atomically. It never replaces an existing
// identity, including a deletion tombstone. The principal must be verified by
// the caller; creating a Cognito account or a device session is not handled.
func (r *Repository) InitializeAccount(ctx context.Context, p Principal, epoch, opID string) error {
	pk, err := principalKey(p)
	if err != nil || epoch == "" || opID == "" || len(opID) > 128 {
		return ErrInvalid
	}
	input, err := json.Marshal(struct{ Action, Epoch string }{"initialize-account", epoch})
	if err != nil {
		return err
	}
	digest := sha256.Sum256(input)
	opHash := sha256.Sum256([]byte(opID))
	opKey := "OP#" + hex.EncodeToString(opHash[:])
	identity := key(pk, "IDENTITY")
	identity["state"] = s("ACTIVE")
	meta := key(pk, "META")
	meta["state"] = s("ACTIVE")
	meta["revision"] = n(1)
	items := []types.TransactWriteItem{
		{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConditionExpression: aws.String("#epoch = :epoch"), ExpressionAttributeNames: map[string]string{"#epoch": "epoch"}, ExpressionAttributeValues: map[string]types.AttributeValue{":epoch": s(epoch)}}},
		{Put: &types.Put{TableName: aws.String(r.identityTable), Item: identity, ConditionExpression: aws.String("attribute_not_exists(pk)")}},
		{Put: &types.Put{TableName: aws.String(r.table), Item: meta, ConditionExpression: aws.String("attribute_not_exists(pk)")}},
	}
	for _, category := range domain.Defaults() {
		v := CategoryVersion{Category: category, Revision: 1, Epoch: epoch}
		item, err := attributevalue.MarshalMap(v)
		if err != nil {
			return err
		}
		item["pk"], item["sk"] = s(pk), s(categoryKey(category.ID))
		reservation := key(pk, categoryNameKey(category.Kind, category.Name))
		reservation["categoryId"] = s(category.ID)
		items = append(items, types.TransactWriteItem{Put: &types.Put{TableName: aws.String(r.table), Item: item, ConditionExpression: aws.String("attribute_not_exists(pk)")}}, types.TransactWriteItem{Put: &types.Put{TableName: aws.String(r.table), Item: reservation, ConditionExpression: aws.String("attribute_not_exists(pk)")}})
	}
	op := key(pk, opKey)
	op["digest"] = s(hex.EncodeToString(digest[:]))
	op["resultRevision"] = n(1)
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
	if readErr == nil && len(stored.Responses) == 4 {
		currentEpoch, ok := stored.Responses[2].Item["epoch"].(*types.AttributeValueMemberS)
		if !ok || currentEpoch.Value != epoch {
			return ErrConflict
		}
		for _, i := range []int{0, 1} {
			if state, exists := stored.Responses[i].Item["state"].(*types.AttributeValueMemberS); exists && state.Value != "ACTIVE" {
				return ErrConflict
			}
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
			if result.Revision != 1 {
				return errors.New("invalid initialization record")
			}
			for _, i := range []int{0, 1} {
				state, ok := stored.Responses[i].Item["state"].(*types.AttributeValueMemberS)
				if !ok || state.Value != "ACTIVE" {
					return ErrConflict
				}
			}
			return nil
		}
		var canceled *types.TransactionCanceledException
		if errors.As(err, &canceled) {
			for _, reason := range canceled.CancellationReasons {
				if aws.ToString(reason.Code) == "ConditionalCheckFailed" {
					return ErrConflict
				}
			}
			for _, reason := range canceled.CancellationReasons {
				if aws.ToString(reason.Code) == "TransactionConflict" {
					return ErrRetryable
				}
			}
		}
	}
	return fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
}
