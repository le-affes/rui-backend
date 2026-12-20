package deletion

import (
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider/types"
	"rui/internal/identity"
)

type CognitoRemover struct {
	Client     *cognitoidentityprovider.Client
	UserPoolID string
}

func (r CognitoRemover) Remove(ctx context.Context, p identity.Principal, _ string) error {
	if r.Client == nil || r.UserPoolID == "" || !p.Valid() {
		return errors.New("cognito remover is not configured")
	}
	_, err := r.Client.AdminDeleteUser(ctx, &cognitoidentityprovider.AdminDeleteUserInput{UserPoolId: aws.String(r.UserPoolID), Username: aws.String(p.Subject)})
	var missing *types.ResourceNotFoundException
	if errors.As(err, &missing) {
		return nil
	}
	return err
}
