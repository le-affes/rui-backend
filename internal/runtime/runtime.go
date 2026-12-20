package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"os"
	"rui/internal/adapter/dynamoreader"
	"rui/internal/api"
	"rui/internal/auth"
	"rui/internal/identity"
	"rui/internal/persistence/dynamo"
	"rui/internal/service"
)

func Production() (*api.Handler, error) {
	cfg, err := config.LoadDefaultConfig(context.Background())
	if err != nil {
		return nil, err
	}
	table, id, secretARN := os.Getenv("RUI_DATA_TABLE"), os.Getenv("RUI_IDENTITY_TABLE"), os.Getenv("RUI_CURSOR_KEY_SECRET_ARN")
	if table == "" || id == "" || secretARN == "" {
		return nil, errors.New("RUI_DATA_TABLE, RUI_IDENTITY_TABLE and RUI_CURSOR_KEY_SECRET_ARN are required")
	}
	secret, err := NewCursorKeys(secretsmanager.NewFromConfig(cfg), secretARN)
	if err != nil {
		return nil, err
	}
	keys, err := secret.Load(context.Background())
	if err != nil {
		return nil, err
	}
	key, previousKeys := keys[0], keys[1:]
	repo, err := dynamo.New(dynamodb.NewFromConfig(cfg), table, id)
	if err != nil {
		return nil, err
	}
	reader, err := dynamoreader.New(repo, 100, 100000)
	if err != nil {
		return nil, err
	}
	finance, err := service.NewFinance(reader, key, previousKeys...)
	if err != nil {
		return nil, err
	}
	periodStore, err := dynamoreader.NewPeriodStore(repo)
	if err != nil {
		return nil, err
	}
	commandStore, err := dynamoreader.NewCommandStore(repo)
	if err != nil {
		return nil, err
	}
	periods, err := service.NewPeriods(periodStore, key, previousKeys...)
	if err != nil {
		return nil, err
	}
	commands, err := service.NewCommands(commandStore, key, previousKeys...)
	if err != nil {
		return nil, err
	}
	sessions, err := dynamo.NewSessionStore(repo)
	if err != nil {
		return nil, err
	}
	verifier, err := auth.NewCognitoVerifier(os.Getenv("RUI_COGNITO_ISSUER"), os.Getenv("RUI_COGNITO_CLIENT_ID"))
	if err != nil {
		return nil, err
	}
	a, err := auth.New(verifier, sessions, accountProvisioner{repo: repo})
	if err != nil {
		return nil, err
	}
	return api.NewHandlerWithCommands(a, finance, periods, commands)
}

type accountProvisioner struct{ repo *dynamo.Repository }

func (a accountProvisioner) CheckActive(ctx context.Context, p identity.Principal) error {
	return a.repo.CheckActive(ctx, p)
}
func (a accountProvisioner) Initialize(ctx context.Context, p identity.Principal) error {
	epoch, err := a.repo.CurrentEpoch(ctx)
	if err != nil {
		return err
	}
	h := sha256.Sum256([]byte(p.Issuer + "\x00" + p.Subject))
	return a.repo.InitializeAccount(ctx, p, epoch, "cognito-"+hex.EncodeToString(h[:16]))
}
