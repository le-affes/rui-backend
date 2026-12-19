package dynamo

import (
	"context"
	"errors"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

var (
	ErrReadChanged = errors.New("financial data changed during read")
	ErrReadLimit   = errors.New("snapshot exceeds configured limit")
)

// This bounds an estimate of retained snapshot data, including conservative
// per-container overhead. It is not a hard process-memory limit: the SDK has
// already decoded a page, and later materialization requires more memory.
const snapshotByteBudget = 32 << 20

func snapshotItemWeight(item map[string]types.AttributeValue) (int, error) {
	var weight func(types.AttributeValue, int) (int, error)
	weight = func(v types.AttributeValue, depth int) (int, error) {
		if depth > 64 {
			return 0, ErrReadLimit
		}
		n := 128
		switch x := v.(type) {
		case *types.AttributeValueMemberS:
			n += len(x.Value)
		case *types.AttributeValueMemberN:
			n += len(x.Value)
		case *types.AttributeValueMemberB:
			n += len(x.Value)
		case *types.AttributeValueMemberBOOL, *types.AttributeValueMemberNULL:
		case *types.AttributeValueMemberSS:
			for _, s := range x.Value {
				n += 32 + len(s)
			}
		case *types.AttributeValueMemberNS:
			for _, s := range x.Value {
				n += 32 + len(s)
			}
		case *types.AttributeValueMemberBS:
			for _, b := range x.Value {
				n += 32 + len(b)
			}
		case *types.AttributeValueMemberL:
			for _, child := range x.Value {
				size, err := weight(child, depth+1)
				if err != nil {
					return 0, err
				}
				n += size
				if n > snapshotByteBudget {
					return 0, ErrReadLimit
				}
			}
		case *types.AttributeValueMemberM:
			for key, child := range x.Value {
				size, err := weight(child, depth+1)
				if err != nil {
					return 0, err
				}
				n += len(key) + size
				if n > snapshotByteBudget {
					return 0, ErrReadLimit
				}
			}
		default:
			return 0, ErrReadLimit
		}
		if n > snapshotByteBudget {
			return 0, ErrReadLimit
		}
		return n, nil
	}
	total := 256
	for name, value := range item {
		size, err := weight(value, 0)
		if err != nil {
			return 0, err
		}
		total += len(name) + size
		if total > snapshotByteBudget {
			return 0, ErrReadLimit
		}
	}
	return total, nil
}

type revision struct {
	epoch  string
	number int64
}

// Snapshot is an internal coherent read. Items include storage metadata and
// must never be returned directly to API clients or used as an export.
type Snapshot struct {
	Epoch    string
	Revision int64
	Items    []map[string]types.AttributeValue
}

// ReadRevision reads account guards, restoration epoch and revision together.
// It never updates session activity and must only be called for a verified
// identity after a separately enforced device-session check.
func (r *Repository) ReadRevision(ctx context.Context, p Principal) (string, int64, error) {
	pk, err := principalKey(p)
	if err != nil {
		return "", 0, err
	}
	v, err := r.snapshotRevision(ctx, pk)
	if err != nil {
		return "", 0, err
	}
	return v.epoch, v.number, nil
}

// snapshotRevision reads the durable identity, restoration epoch, and account
// metadata as one transaction. They must all exist and the account be active.
func (r *Repository) snapshotRevision(ctx context.Context, pk string) (revision, error) {
	out, err := r.client.TransactGetItems(ctx, &dynamodb.TransactGetItemsInput{TransactItems: []types.TransactGetItem{
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key(pk, "IDENTITY")}},
		{Get: &types.Get{TableName: aws.String(r.identityTable), Key: key("SYSTEM", "RESTORE_EPOCH")}},
		{Get: &types.Get{TableName: aws.String(r.table), Key: key(pk, "META")}},
	}})
	if err != nil {
		return revision{}, err
	}
	if len(out.Responses) != 3 {
		return revision{}, errors.New("incomplete revision response")
	}
	for _, i := range []int{0, 2} {
		state, ok := out.Responses[i].Item["state"].(*types.AttributeValueMemberS)
		if !ok || state.Value != "ACTIVE" {
			return revision{}, ErrConflict
		}
	}
	epoch, ok := out.Responses[1].Item["epoch"].(*types.AttributeValueMemberS)
	if !ok || epoch.Value == "" {
		return revision{}, errors.New("missing restoration epoch")
	}
	raw, ok := out.Responses[2].Item["revision"].(*types.AttributeValueMemberN)
	if !ok {
		return revision{}, errors.New("missing account revision")
	}
	n, err := strconv.ParseInt(raw.Value, 10, 64)
	if err != nil || n < 0 {
		return revision{}, errors.New("invalid account revision")
	}
	return revision{epoch.Value, n}, nil
}

// ReadSnapshot detects concurrent financial changes. It returns no partial data
// when the revision changes or limits are reached. This is an internal data
// primitive, not a public paginated API or a substitute for session checks.
func (r *Repository) ReadSnapshot(ctx context.Context, p Principal, maxPages, maxItems int) (*Snapshot, error) {
	return r.readSnapshot(ctx, p, maxPages, maxItems, 0)
}

// pageSize is zero for DynamoDB's default. A bounded size also permits testing
// multi-page behavior without manufacturing large volumes of data.
func (r *Repository) readSnapshot(ctx context.Context, p Principal, maxPages, maxItems int, pageSize int32) (*Snapshot, error) {
	pk, err := principalKey(p)
	if err != nil || maxPages <= 0 || maxItems <= 0 || pageSize < 0 {
		return nil, ErrInvalid
	}
	before, err := r.snapshotRevision(ctx, pk)
	if err != nil {
		return nil, err
	}
	var records []map[string]types.AttributeValue
	retainedBytes := 0
	var cursor map[string]types.AttributeValue
	for page := 0; ; page++ {
		if page >= maxPages {
			return nil, ErrReadLimit
		}
		input := &dynamodb.QueryInput{TableName: aws.String(r.table), KeyConditionExpression: aws.String("pk = :pk"), ExpressionAttributeValues: map[string]types.AttributeValue{":pk": s(pk)}, ConsistentRead: aws.Bool(true), ExclusiveStartKey: cursor}
		if pageSize > 0 {
			input.Limit = aws.Int32(pageSize)
		}
		out, err := r.client.Query(ctx, input)
		if err != nil {
			return nil, err
		}
		if len(out.Items) > maxItems-len(records) {
			return nil, ErrReadLimit
		}
		for _, item := range out.Items {
			size, err := snapshotItemWeight(item)
			if err != nil || size > snapshotByteBudget-retainedBytes {
				return nil, ErrReadLimit
			}
			retainedBytes += size
		}
		records = append(records, out.Items...)
		if len(out.LastEvaluatedKey) == 0 {
			break
		}
		cursor = out.LastEvaluatedKey
	}
	after, err := r.snapshotRevision(ctx, pk)
	if err != nil {
		return nil, err
	}
	if before != after {
		return nil, ErrReadChanged
	}
	return &Snapshot{Epoch: before.epoch, Revision: before.number, Items: records}, nil
}
