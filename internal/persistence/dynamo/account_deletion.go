package dynamo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// BeginAccountDeletion blocks the identity and financial writes atomically.
// It does not delete the Cognito user or mark the account deletion complete.
func (r *Repository) BeginAccountDeletion(ctx context.Context, p Principal, epoch, deletionID string) error {
	pk, err := principalKey(p)
	if err != nil || epoch == "" || deletionID == "" || len(deletionID) > 128 {
		return ErrInvalid
	}
	_, err = r.client.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: []types.TransactWriteItem{
		{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConditionExpression: aws.String("#epoch = :epoch"), ExpressionAttributeNames: map[string]string{"#epoch": "epoch"}, ExpressionAttributeValues: map[string]types.AttributeValue{":epoch": s(epoch)}}},
		{Update: &types.Update{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY"), UpdateExpression: aws.String("SET #state = :deleting, #deletion = :id"), ConditionExpression: aws.String("#state = :active AND attribute_not_exists(#deletion)"), ExpressionAttributeNames: map[string]string{"#state": "state", "#deletion": "deletionId"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": s("ACTIVE"), ":deleting": s("DELETING"), ":id": s(deletionID)}}},
		{Update: &types.Update{TableName: aws.String(r.table), Key: key(pk, "META"), UpdateExpression: aws.String("SET #state = :deleting, #revision = #revision + :one"), ConditionExpression: aws.String("#state = :active AND attribute_exists(#revision)"), ExpressionAttributeNames: map[string]string{"#state": "state", "#revision": "revision"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": s("ACTIVE"), ":deleting": s("DELETING"), ":one": n(1)}}},
	}})
	if err == nil {
		return nil
	}
	// The financial META may already have been removed by the cleanup worker.
	// A durable identity tombstone with the same deletion ID proves acceptance.
	out, readErr := r.client.TransactGetItems(ctx, &dynamodb.TransactGetItemsInput{TransactItems: []types.TransactGetItem{
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH")}},
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY")}},
	}})
	if readErr == nil && len(out.Responses) == 2 {
		current, ok := out.Responses[0].Item["epoch"].(*types.AttributeValueMemberS)
		if !ok || current.Value != epoch {
			return ErrConflict
		}
		state, ok := out.Responses[1].Item["state"].(*types.AttributeValueMemberS)
		if ok && state.Value == "DELETING" {
			id, ok := out.Responses[1].Item["deletionId"].(*types.AttributeValueMemberS)
			if !ok || id.Value != deletionID {
				return ErrConflict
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

type FinancialDeletionResult struct {
	Deleted              int
	FinancialDataRemoved bool
}

// DeleteFinancialBatch removes only the supplied synthetic/user partition, in
// bounded, repeatable batches. A true result means the financial table had no
// remaining records; identity deletion, backups and overall completion remain
// outside this function. The durable IDENTITY and SYSTEM records are retained.
func (r *Repository) DeleteFinancialBatch(ctx context.Context, p Principal, epoch, deletionID string, maxItems int) (FinancialDeletionResult, error) {
	pk, err := principalKey(p)
	if err != nil || epoch == "" || deletionID == "" || len(deletionID) > 128 || maxItems < 1 || maxItems > 98 {
		return FinancialDeletionResult{}, ErrInvalid
	}
	out, err := r.client.Query(ctx, &dynamodb.QueryInput{TableName: aws.String(r.table), KeyConditionExpression: aws.String("pk = :pk"), ExpressionAttributeValues: map[string]types.AttributeValue{":pk": s(pk)}, ConsistentRead: aws.Bool(true), Limit: aws.Int32(int32(maxItems))})
	if err != nil {
		return FinancialDeletionResult{}, err
	}
	if len(out.Items) > maxItems || len(out.Items) == 0 && len(out.LastEvaluatedKey) > 0 {
		return FinancialDeletionResult{}, ErrReadLimit
	}
	var keys []string
	for _, item := range out.Items {
		itemPK, ok := item["pk"].(*types.AttributeValueMemberS)
		sk, okSK := item["sk"].(*types.AttributeValueMemberS)
		if !ok || !okSK || itemPK.Value != pk || sk.Value == "" || strings.HasPrefix(sk.Value, "SYSTEM#") {
			return FinancialDeletionResult{}, errors.New("invalid financial cleanup key")
		}
		keys = append(keys, sk.Value)
	}
	guardEpoch := types.TransactWriteItem{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConditionExpression: aws.String("#epoch = :epoch"), ExpressionAttributeNames: map[string]string{"#epoch": "epoch"}, ExpressionAttributeValues: map[string]types.AttributeValue{":epoch": s(epoch)}}}
	guardIdentity := types.TransactWriteItem{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY"), ConditionExpression: aws.String("#state = :deleting AND #deletion = :id"), ExpressionAttributeNames: map[string]string{"#state": "state", "#deletion": "deletionId"}, ExpressionAttributeValues: map[string]types.AttributeValue{":deleting": s("DELETING"), ":id": s(deletionID)}}}
	items := []types.TransactWriteItem{guardEpoch, guardIdentity}
	if len(keys) == 0 {
		// The identity update is conditional and never marks overall deletion as
		// complete. It records only that this financial partition was empty.
		items[1] = types.TransactWriteItem{Update: &types.Update{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY"), UpdateExpression: aws.String("SET #financial = :true"), ConditionExpression: aws.String("#state = :deleting AND #deletion = :id"), ExpressionAttributeNames: map[string]string{"#state": "state", "#deletion": "deletionId", "#financial": "financialDataRemoved"}, ExpressionAttributeValues: map[string]types.AttributeValue{":deleting": s("DELETING"), ":id": s(deletionID), ":true": &types.AttributeValueMemberBOOL{Value: true}}}}
	} else {
		for _, sk := range keys {
			items = append(items, types.TransactWriteItem{Delete: &types.Delete{TableName: aws.String(r.table), Key: key(pk, sk)}})
		}
	}
	encoded, _ := json.Marshal(struct {
		PK, Epoch, DeletionID string
		Keys                  []string
	}{pk, epoch, deletionID, keys})
	hash := sha256.Sum256(encoded)
	token := hex.EncodeToString(hash[:16])
	_, err = r.client.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items, ClientRequestToken: aws.String(token)})
	if err != nil {
		var canceled *types.TransactionCanceledException
		if errors.As(err, &canceled) {
			for _, reason := range canceled.CancellationReasons {
				if aws.ToString(reason.Code) == "ConditionalCheckFailed" {
					return FinancialDeletionResult{}, ErrConflict
				}
			}
			for _, reason := range canceled.CancellationReasons {
				if aws.ToString(reason.Code) == "TransactionConflict" {
					return FinancialDeletionResult{}, ErrRetryable
				}
			}
		}
		return FinancialDeletionResult{}, fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
	}
	return FinancialDeletionResult{Deleted: len(keys), FinancialDataRemoved: len(keys) == 0}, nil
}
