package runtime

import (
	"context"
	"encoding/base64"
	"errors"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"os"
	"rui/internal/adapter/dynamoreader"
	"rui/internal/api"
	"rui/internal/auth"
	"rui/internal/persistence/dynamo"
	"rui/internal/service"
)

func Production() (*api.Handler, error) {
	cfg, err := config.LoadDefaultConfig(context.Background())
	if err != nil {
		return nil, err
	}
	table, id, keyText := os.Getenv("RUI_DATA_TABLE"), os.Getenv("RUI_IDENTITY_TABLE"), os.Getenv("RUI_CURSOR_KEY")
	if table == "" || id == "" || keyText == "" {
		return nil, errors.New("RUI_DATA_TABLE, RUI_IDENTITY_TABLE and RUI_CURSOR_KEY are required")
	}
	key, err := base64.RawStdEncoding.DecodeString(keyText)
	if err != nil || len(key) < 32 {
		return nil, errors.New("RUI_CURSOR_KEY must be base64 and at least 32 bytes")
	}
	repo, err := dynamo.New(dynamodb.NewFromConfig(cfg), table, id)
	if err != nil {
		return nil, err
	}
	reader, err := dynamoreader.New(repo, 100, 100000)
	if err != nil {
		return nil, err
	}
	finance, err := service.NewFinance(reader, key)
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
	periods, err := service.NewPeriods(periodStore, key)
	if err != nil {
		return nil, err
	}
	commands, err := service.NewCommands(commandStore, key)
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
	a, err := auth.New(verifier, sessions, repo)
	if err != nil {
		return nil, err
	}
	return api.NewHandlerWithCommands(a, finance, periods, commands)
}
