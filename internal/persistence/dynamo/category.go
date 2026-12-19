package dynamo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"rui/internal/domain"
)

// CategoryVersion must be obtained from a trusted repository read. The
// transaction rechecks its revision, identity, name and type before writing.
type CategoryVersion struct {
	Category domain.Category `dynamodbav:"category"`
	Revision int64           `dynamodbav:"revision"`
	Epoch    string          `dynamodbav:"-"`
}

func categoryKey(id string) string {
	h := sha256.Sum256([]byte(id))
	return "CATEGORY#" + hex.EncodeToString(h[:])
}
func categoryNameKey(kind, name string) string {
	h := sha256.Sum256([]byte(domain.CategoryNameKey(name)))
	return "CATNAME#" + kind + "#" + hex.EncodeToString(h[:])
}

// GetCategory reads the category alongside the active-account guards and
// restoration epoch. It does not authenticate or validate a device session.
func (r *Repository) GetCategory(ctx context.Context, p Principal, categoryID string) (CategoryVersion, error) {
	pk, err := principalKey(p)
	if err != nil || categoryID == "" || !utf8.ValidString(categoryID) {
		return CategoryVersion{}, ErrInvalid
	}
	out, err := r.client.TransactGetItems(ctx, &dynamodb.TransactGetItemsInput{TransactItems: []types.TransactGetItem{
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, "META")}},
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, categoryKey(categoryID))}},
	}})
	if err != nil {
		return CategoryVersion{}, err
	}
	if len(out.Responses) != 4 {
		return CategoryVersion{}, errors.New("incomplete category response")
	}
	for _, i := range []int{0, 1} {
		state, ok := out.Responses[i].Item["state"].(*types.AttributeValueMemberS)
		if !ok || state.Value != "ACTIVE" {
			return CategoryVersion{}, ErrConflict
		}
	}
	epoch, ok := out.Responses[2].Item["epoch"].(*types.AttributeValueMemberS)
	if !ok || epoch.Value == "" {
		return CategoryVersion{}, errors.New("missing restoration epoch")
	}
	if len(out.Responses[3].Item) == 0 {
		return CategoryVersion{}, domain.ErrNotFound
	}
	var stored CategoryVersion
	if err := attributevalue.UnmarshalMap(out.Responses[3].Item, &stored); err != nil {
		return CategoryVersion{}, err
	}
	if stored.Category.ID != categoryID || !stored.Category.Valid() || stored.Revision <= 0 {
		return CategoryVersion{}, errors.New("invalid stored category")
	}
	stored.Epoch = epoch.Value
	return stored, nil
}

// SaveCategory creates a category when previous is nil or updates it with an
// explicit previous revision. Archived categories cannot be reactivated.
func (r *Repository) SaveCategory(ctx context.Context, p Principal, epoch string, previous *CategoryVersion, category domain.Category, opID string) (CategoryVersion, error) {
	if category.Archived {
		return CategoryVersion{}, ErrInvalid
	}
	return r.writeCategory(ctx, p, epoch, previous, category, opID, false)
}

// ArchiveCategory preserves the record and removes its active-name reservation.
func (r *Repository) ArchiveCategory(ctx context.Context, p Principal, previous CategoryVersion, opID string) (CategoryVersion, error) {
	category := previous.Category
	category.Archived = true
	return r.writeCategory(ctx, p, previous.Epoch, &previous, category, opID, true)
}

func (r *Repository) writeCategory(ctx context.Context, p Principal, epoch string, previous *CategoryVersion, category domain.Category, opID string, archive bool) (CategoryVersion, error) {
	pk, err := principalKey(p)
	if err != nil || epoch == "" || opID == "" || len(opID) > 128 || !category.Valid() || !utf8.ValidString(category.ID) || !utf8.ValidString(category.Name) || category.Archived != archive {
		return CategoryVersion{}, ErrInvalid
	}
	if previous == nil && archive {
		return CategoryVersion{}, ErrInvalid
	}
	revision := int64(1)
	if previous != nil {
		if previous.Revision <= 0 || previous.Revision == math.MaxInt64 || previous.Epoch != epoch || previous.Category.Archived || !previous.Category.Valid() || previous.Category.ID != category.ID || previous.Category.Kind != category.Kind {
			return CategoryVersion{}, ErrInvalid
		}
		revision = previous.Revision + 1
		if archive && (previous.Category.Name != category.Name || previous.Category.Icon != category.Icon || previous.Category.Color != category.Color) {
			return CategoryVersion{}, ErrInvalid
		}
	}
	result := CategoryVersion{Category: category, Revision: revision, Epoch: epoch}
	request, err := json.Marshal(struct {
		Action   string
		Epoch    string
		Previous *CategoryVersion
		Category domain.Category
	}{"save-category", epoch, previous, category})
	if err != nil {
		return CategoryVersion{}, err
	}
	digest := sha256.Sum256(request)
	opHash := sha256.Sum256([]byte(opID))
	opKey := "OP#" + hex.EncodeToString(opHash[:])
	item, err := attributevalue.MarshalMap(result)
	if err != nil {
		return CategoryVersion{}, err
	}
	item["pk"], item["sk"] = s(pk), s(categoryKey(category.ID))
	condition := "attribute_not_exists(pk)"
	var names map[string]string
	var values map[string]types.AttributeValue
	if previous != nil {
		condition = "#rev = :rev AND #cat.#id = :id AND #cat.#name = :name AND #cat.#kind = :kind AND #cat.#archived = :active"
		names = map[string]string{"#rev": "revision", "#cat": "category", "#id": "ID", "#name": "Name", "#kind": "Kind", "#archived": "Archived"}
		values = map[string]types.AttributeValue{":rev": n(previous.Revision), ":id": s(previous.Category.ID), ":name": s(previous.Category.Name), ":kind": s(previous.Category.Kind), ":active": &types.AttributeValueMemberBOOL{Value: false}}
	}
	actions := []types.TransactWriteItem{
		{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY"), ConditionExpression: aws.String("#state = :active"), ExpressionAttributeNames: map[string]string{"#state": "state"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": s("ACTIVE")}}},
		{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConditionExpression: aws.String("#epoch = :epoch"), ExpressionAttributeNames: map[string]string{"#epoch": "epoch"}, ExpressionAttributeValues: map[string]types.AttributeValue{":epoch": s(epoch)}}},
		{Update: &types.Update{TableName: aws.String(r.table), Key: key(pk, "META"), UpdateExpression: aws.String("SET #revision = #revision + :one"), ConditionExpression: aws.String("#state = :active AND attribute_exists(#revision)"), ExpressionAttributeNames: map[string]string{"#state": "state", "#revision": "revision"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": s("ACTIVE"), ":one": n(1)}}},
		{Put: &types.Put{TableName: aws.String(r.table), Item: item, ConditionExpression: aws.String(condition), ExpressionAttributeNames: names, ExpressionAttributeValues: values}},
	}
	newName := categoryNameKey(category.Kind, category.Name)
	oldName := ""
	if previous != nil {
		oldName = categoryNameKey(previous.Category.Kind, previous.Category.Name)
	}
	if !archive && (previous == nil || oldName != newName) {
		reservation := key(pk, newName)
		reservation["categoryId"] = s(category.ID)
		actions = append(actions, types.TransactWriteItem{Put: &types.Put{TableName: aws.String(r.table), Item: reservation, ConditionExpression: aws.String("attribute_not_exists(pk)")}})
	}
	if previous != nil {
		if archive || oldName != newName {
			actions = append(actions, types.TransactWriteItem{Delete: &types.Delete{TableName: aws.String(r.table), Key: key(pk, oldName), ConditionExpression: aws.String("#owner = :id"), ExpressionAttributeNames: map[string]string{"#owner": "categoryId"}, ExpressionAttributeValues: map[string]types.AttributeValue{":id": s(category.ID)}}})
		} else {
			actions = append(actions, types.TransactWriteItem{ConditionCheck: &types.ConditionCheck{TableName: aws.String(r.table), Key: key(pk, oldName), ConditionExpression: aws.String("#owner = :id"), ExpressionAttributeNames: map[string]string{"#owner": "categoryId"}, ExpressionAttributeValues: map[string]types.AttributeValue{":id": s(category.ID)}}})
		}
	}
	opItem := key(pk, opKey)
	opItem["digest"] = s(hex.EncodeToString(digest[:]))
	opItem["resultRevision"] = n(revision)
	actions = append(actions, types.TransactWriteItem{Put: &types.Put{TableName: aws.String(r.table), Item: opItem, ConditionExpression: aws.String("attribute_not_exists(pk)")}})
	_, err = r.client.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: actions})
	if err == nil {
		return result, nil
	}
	// A transaction response can be lost after commit. Resolve identity, epoch
	// and idempotency record atomically; an absent record is not proof of failure.
	stored, readErr := r.client.TransactGetItems(ctx, &dynamodb.TransactGetItemsInput{TransactItems: []types.TransactGetItem{
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, "META")}},
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, opKey)}},
	}})
	if readErr == nil && len(stored.Responses) != 4 {
		return CategoryVersion{}, ErrOutcomeUnknown
	}
	if readErr == nil {
		for _, i := range []int{0, 1} {
			state, ok := stored.Responses[i].Item["state"].(*types.AttributeValueMemberS)
			if !ok || state.Value != "ACTIVE" {
				return CategoryVersion{}, ErrConflict
			}
		}
		gotEpoch, ok := stored.Responses[2].Item["epoch"].(*types.AttributeValueMemberS)
		if !ok || gotEpoch.Value != epoch {
			return CategoryVersion{}, ErrConflict
		}
		if len(stored.Responses[3].Item) > 0 {
			var op struct {
				Digest   string `dynamodbav:"digest"`
				Revision int64  `dynamodbav:"resultRevision"`
			}
			if e := attributevalue.UnmarshalMap(stored.Responses[3].Item, &op); e != nil {
				return CategoryVersion{}, e
			}
			if op.Digest != hex.EncodeToString(digest[:]) {
				return CategoryVersion{}, ErrIdempotency
			}
			if op.Revision != revision {
				return CategoryVersion{}, errors.New("invalid operation record")
			}
			return result, nil
		}
	}
	var cancelled *types.TransactionCanceledException
	if readErr == nil && errors.As(err, &cancelled) {
		for _, reason := range cancelled.CancellationReasons {
			if aws.ToString(reason.Code) == "ConditionalCheckFailed" {
				return CategoryVersion{}, ErrConflict
			}
		}
		for _, reason := range cancelled.CancellationReasons {
			if aws.ToString(reason.Code) == "TransactionConflict" {
				return CategoryVersion{}, ErrRetryable
			}
		}
	}
	return CategoryVersion{}, fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
}
