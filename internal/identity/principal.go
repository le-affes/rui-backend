// Package identity defines the identity established by an authentication layer.
package identity

// Principal must be derived from verified identity claims, never request data.
type Principal struct {
	Issuer  string
	Subject string
}

func (p Principal) Valid() bool { return p.Issuer != "" && p.Subject != "" }
