package dynamo

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"rui/internal/identity"
	"rui/internal/session"
	"time"
)

// SessionStore persists device sessions in the identity table. It is an
// implementation of the product's admission checks, not a Cognito verifier.
// The caller must validate the Cognito token and account before calling Start.
type SessionStore struct {
	repo *Repository
	now  func() time.Time
}
type sessionClient interface {
	PutItem(context.Context, *dynamodb.PutItemInput, ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	UpdateItem(context.Context, *dynamodb.UpdateItemInput, ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
}

func NewSessionStore(repo *Repository) (*SessionStore, error) {
	if repo == nil {
		return nil, ErrInvalid
	}
	return &SessionStore{repo: repo, now: time.Now}, nil
}
func (s *SessionStore) Start(ctx context.Context, p identity.Principal) (string, error) {
	if !p.Valid() {
		return "", session.ErrInactive
	}
	pk, e := principalKey(p)
	if e != nil {
		return "", e
	}
	var raw [32]byte
	if _, e = rand.Read(raw[:]); e != nil {
		return "", e
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	hash := sha256.Sum256(raw[:])
	sk := "SESSION#" + base64.RawURLEncoding.EncodeToString(hash[:])
	now := s.now()
	if now.IsZero() {
		return "", session.ErrInactive
	}
	item := key(pk, sk)
	item["state"] = sval("ACTIVE")
	item["expiresAt"] = n(now.Add(session.Inactivity).Unix())
	item["lastActivity"] = n(now.Unix())
	item["revision"] = n(1)
	item["issuer"] = sval(p.Issuer)
	item["subject"] = sval(p.Subject)
	c, ok := s.repo.client.(sessionClient)
	if !ok {
		return "", errors.New("dynamodb client lacks session writes")
	}
	_, e = c.PutItem(ctx, &dynamodb.PutItemInput{TableName: aws.String(s.repo.identityTable), Item: item, ConditionExpression: aws.String("attribute_not_exists(pk)")})
	if e != nil {
		return "", e
	}
	return token, nil
}
func (s *SessionStore) item(ctx context.Context, p identity.Principal, token string) (map[string]types.AttributeValue, error) {
	pk, e := principalKey(p)
	if e != nil {
		return nil, e
	}
	raw, e := base64.RawURLEncoding.DecodeString(token)
	if e != nil || len(raw) != 32 {
		return nil, session.ErrInactive
	}
	h := sha256.Sum256(raw)
	out, e := s.repo.client.GetItem(ctx, &dynamodb.GetItemInput{TableName: aws.String(s.repo.identityTable), Key: key(pk, "SESSION#"+base64.RawURLEncoding.EncodeToString(h[:])), ConsistentRead: aws.Bool(true)})
	if e != nil {
		return nil, e
	}
	if len(out.Item) == 0 {
		return nil, session.ErrInactive
	}
	return out.Item, nil
}
func (s *SessionStore) Check(ctx context.Context, p identity.Principal, token string) error {
	item, e := s.item(ctx, p, token)
	if e != nil {
		return e
	}
	return checkSessionItem(item, s.now())
}
func (s *SessionStore) Activity(ctx context.Context, p identity.Principal, token string) error {
	return s.update(ctx, p, token, true)
}
func (s *SessionStore) Revoke(ctx context.Context, p identity.Principal, token string) error {
	return s.update(ctx, p, token, false)
}
func (s *SessionStore) update(ctx context.Context, p identity.Principal, token string, activity bool) error {
	pk, sk, e := sessionKey(p, token)
	if e != nil {
		return e
	}
	// The conditional update is the single DynamoDB serialization point. A
	// read-before-write would let a paused process carry stale session state.
	now := s.now()
	if now.IsZero() {
		return session.ErrInactive
	}
	expr := "SET #state=:revoked, #revision=#revision+:one"
	condition := "#state=:active"
	vals := map[string]types.AttributeValue{":active": sval("ACTIVE"), ":one": n(1)}
	names := map[string]string{"#state": "state", "#revision": "revision"}
	if activity {
		expr = "SET #last=:now, #expires=:new, #revision=#revision+:one"
		condition = "#state=:active AND #expires > :expiry"
		names["#last"] = "lastActivity"
		names["#expires"] = "expiresAt"
		vals[":now"] = n(now.Unix())
		vals[":expiry"] = n(now.Unix())
		vals[":new"] = n(now.Add(session.Inactivity).Unix())
	} else {
		vals[":revoked"] = sval("REVOKED")
	}
	c, ok := s.repo.client.(sessionClient)
	if !ok {
		return errors.New("dynamodb client lacks session writes")
	}
	_, e = c.UpdateItem(ctx, &dynamodb.UpdateItemInput{TableName: aws.String(s.repo.identityTable), Key: key(pk, sk), UpdateExpression: aws.String(expr), ConditionExpression: aws.String(condition), ExpressionAttributeNames: names, ExpressionAttributeValues: vals})
	if e != nil {
		var conditional *types.ConditionalCheckFailedException
		if errors.As(e, &conditional) {
			return session.ErrInactive
		}
		if errors.Is(e, context.Canceled) || errors.Is(e, context.DeadlineExceeded) {
			return e
		}
		return fmt.Errorf("%w: %v", ErrOutcomeUnknown, e)
	}
	return nil
}
func sessionKey(p identity.Principal, token string) (string, string, error) {
	pk, err := principalKey(p)
	if err != nil {
		return "", "", session.ErrInactive
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != 32 {
		return "", "", session.ErrInactive
	}
	h := sha256.Sum256(raw)
	return pk, "SESSION#" + base64.RawURLEncoding.EncodeToString(h[:]), nil
}
func checkSessionItem(item map[string]types.AttributeValue, now time.Time) error {
	st, ok := item["state"].(*types.AttributeValueMemberS)
	if !ok || st.Value != "ACTIVE" {
		return session.ErrInactive
	}
	ex, ok := item["expiresAt"].(*types.AttributeValueMemberN)
	if !ok {
		return session.ErrInactive
	}
	var t int64
	if _, e := fmt.Sscan(ex.Value, &t); e != nil || !now.Before(time.Unix(t, 0)) {
		return session.ErrInactive
	}
	return nil
}
func sval(v string) types.AttributeValue { return &types.AttributeValueMemberS{Value: v} }
