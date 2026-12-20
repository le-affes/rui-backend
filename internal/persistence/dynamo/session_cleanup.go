package dynamo

import (
	"context"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"rui/internal/identity"
)

// DeleteSessionsBatch removes only device-session records for a deleting
// identity. The identity tombstone and restore epoch are checked atomically.
func (r *Repository) DeleteSessionsBatch(ctx context.Context, p identity.Principal, epoch, deletionID string, maxItems int) (bool, error) {
	pk, err := principalKey(p)
	if err != nil || epoch == "" || deletionID == "" || maxItems < 1 || maxItems > 98 {
		return false, ErrInvalid
	}
	out, err := r.client.Query(ctx, &dynamodb.QueryInput{TableName: aws.String(r.identityTable), KeyConditionExpression: aws.String("pk = :pk AND begins_with(sk, :prefix)"), ExpressionAttributeValues: map[string]types.AttributeValue{":pk": s(pk), ":prefix": s("SESSION#")}, ConsistentRead: aws.Bool(true), Limit: aws.Int32(int32(maxItems))})
	if err != nil {
		return false, err
	}
	if len(out.Items) > maxItems {
		return false, ErrReadLimit
	}
	items := []types.TransactWriteItem{{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConditionExpression: aws.String("#epoch=:epoch"), ExpressionAttributeNames: map[string]string{"#epoch": "epoch"}, ExpressionAttributeValues: map[string]types.AttributeValue{":epoch": s(epoch)}}}, {ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY"), ConditionExpression: aws.String("#state=:deleting AND #deletion=:id"), ExpressionAttributeNames: map[string]string{"#state": "state", "#deletion": "deletionId"}, ExpressionAttributeValues: map[string]types.AttributeValue{":deleting": s("DELETING"), ":id": s(deletionID)}}}}
	for _, item := range out.Items {
		sk, ok := item["sk"].(*types.AttributeValueMemberS)
		if !ok {
			return false, fmt.Errorf("invalid session cleanup key")
		}
		items = append(items, types.TransactWriteItem{Delete: &types.Delete{TableName: aws.String(r.identityTable), Key: key(pk, sk.Value)}})
	}
	if len(out.Items) == 0 {
		return true, nil
	}
	if _, err = r.client.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items}); err != nil {
		return false, fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
	}
	return len(out.LastEvaluatedKey) == 0, nil
}
