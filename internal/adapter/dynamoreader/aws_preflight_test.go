//go:build integration

package dynamoreader

import (
	"context"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"os"
	"reflect"
	"testing"
	"time"
)

const testAccount = "371181325913"
const testRegion = "us-east-1"
const testDataTable = "rui-test-data"
const testIdentityTable = "rui-test-identity"

func key(pk, sk string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": &types.AttributeValueMemberS{Value: pk}, "sk": &types.AttributeValueMemberS{Value: sk}}
}

// Keep the checks equivalent to persistence/dynamo's integration preflight.
func integrationClient(t *testing.T) *dynamodb.Client {
	t.Helper()
	if os.Getenv("RUI_TEST_CONFIRM") != "ISOLATED_TABLES_ONLY" {
		t.Skip("set RUI_TEST_CONFIRM=ISOLATED_TABLES_ONLY with dedicated test tables")
	}
	if os.Getenv("RUI_TEST_DATA_TABLE") != testDataTable || os.Getenv("RUI_TEST_IDENTITY_TABLE") != testIdentityTable || os.Getenv("RUI_TEST_AWS_REGION") != testRegion || os.Getenv("RUI_TEST_DYNAMO_ENDPOINT") != "" {
		t.Fatal("expected the authorized test tables in us-east-1, with no custom endpoint")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(testRegion), config.WithSharedConfigProfile("rui"))
	if err != nil {
		t.Fatalf("load AWS profile rui: %v", err)
	}
	identityClient := sts.NewFromConfig(cfg, func(o *sts.Options) { o.BaseEndpoint = aws.String("https://sts.us-east-1.amazonaws.com") })
	identity, err := identityClient.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		t.Fatalf("verify AWS account: %v", err)
	}
	if aws.ToString(identity.Account) != testAccount {
		t.Fatalf("AWS account mismatch; no writes performed")
	}
	client := dynamodb.NewFromConfig(cfg, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String("https://dynamodb.us-east-1.amazonaws.com") })
	for _, name := range []string{testDataTable, testIdentityTable} {
		out, err := client.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(name)})
		if err != nil {
			t.Fatalf("describe test table %s: %v", name, err)
		}
		if out.Table == nil || aws.ToString(out.Table.TableArn) != "arn:aws:dynamodb:"+testRegion+":"+testAccount+":table/"+name || out.Table.TableStatus != types.TableStatusActive {
			t.Fatalf("table identity or state mismatch: %s", name)
		}
		attrs := map[string]types.ScalarAttributeType{}
		for _, a := range out.Table.AttributeDefinitions {
			attrs[aws.ToString(a.AttributeName)] = a.AttributeType
		}
		keys := map[string]types.KeyType{}
		for _, k := range out.Table.KeySchema {
			keys[aws.ToString(k.AttributeName)] = k.KeyType
		}
		if len(keys) != 2 || keys["pk"] != types.KeyTypeHash || keys["sk"] != types.KeyTypeRange || attrs["pk"] != types.ScalarAttributeTypeS || attrs["sk"] != types.ScalarAttributeTypeS {
			t.Fatalf("unexpected key schema: %s", name)
		}
	}
	epoch, err := client.GetItem(ctx, &dynamodb.GetItemInput{TableName: aws.String(testIdentityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConsistentRead: aws.Bool(true)})
	if err != nil {
		t.Fatalf("read restoration epoch: %v", err)
	}
	value, ok := epoch.Item["epoch"].(*types.AttributeValueMemberS)
	if !ok || value.Value == "" {
		t.Fatal("missing restoration epoch")
	}
	initialRecord := epoch.Item
	t.Cleanup(func() {
		checkCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		check, err := client.GetItem(checkCtx, &dynamodb.GetItemInput{TableName: aws.String(testIdentityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConsistentRead: aws.Bool(true)})
		if err != nil {
			t.Errorf("verify restoration epoch: %v", err)
			return
		}
		if !reflect.DeepEqual(check.Item, initialRecord) {
			t.Error("restoration record changed during test")
		}
	})
	t.Logf("confirmed account %s, region %s, tables %s and %s", testAccount, testRegion, testDataTable, testIdentityTable)
	return client
}
