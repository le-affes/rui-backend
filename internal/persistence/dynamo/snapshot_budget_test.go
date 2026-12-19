package dynamo

import (
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestSnapshotWeightIncludesNestedAndBinaryValues(t *testing.T) {
	small, err := snapshotItemWeight(map[string]types.AttributeValue{"x": &types.AttributeValueMemberS{Value: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	large, err := snapshotItemWeight(map[string]types.AttributeValue{"x": &types.AttributeValueMemberM{Value: map[string]types.AttributeValue{"b": &types.AttributeValueMemberB{Value: make([]byte, 4096)}}}})
	if err != nil || large <= small+4096 {
		t.Fatalf("small=%d large=%d err=%v", small, large, err)
	}
	_, err = snapshotItemWeight(map[string]types.AttributeValue{"x": &types.AttributeValueMemberB{Value: make([]byte, snapshotByteBudget)}})
	if !errors.Is(err, ErrReadLimit) {
		t.Fatalf("oversized item accepted: %v", err)
	}
}
