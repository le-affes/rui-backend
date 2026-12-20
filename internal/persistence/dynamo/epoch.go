package dynamo

import (
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func (r *Repository) CurrentEpoch(ctx context.Context) (string, error) {
	out, err := r.client.GetItem(ctx, &dynamodb.GetItemInput{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConsistentRead: aws.Bool(true)})
	if err != nil {
		return "", err
	}
	v, ok := out.Item["epoch"].(*types.AttributeValueMemberS)
	if !ok || v.Value == "" {
		return "", errors.New("restore epoch unavailable")
	}
	return v.Value, nil
}
