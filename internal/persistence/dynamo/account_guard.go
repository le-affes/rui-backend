package dynamo

import (
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"rui/internal/identity"
	"rui/internal/service"
)

func (r *Repository) CheckActive(ctx context.Context, p identity.Principal) error {
	pk, err := principalKey(p)
	if err != nil {
		return service.ErrUnauthorized
	}
	out, err := r.client.GetItem(ctx, &dynamodb.GetItemInput{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY"), ConsistentRead: aws.Bool(true)})
	if err != nil {
		return err
	}
	st, ok := out.Item["state"].(*types.AttributeValueMemberS)
	if !ok || st.Value != "ACTIVE" {
		return errors.New("account is not active")
	}
	return nil
}
