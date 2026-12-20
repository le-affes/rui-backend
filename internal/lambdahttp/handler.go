package lambdahttp

import (
	"bytes"
	"context"
	"encoding/base64"
	"github.com/aws/aws-lambda-go/events"
	"net/http"
	"net/http/httptest"
)

type Handler struct{ next http.Handler }

func New(next http.Handler) *Handler { return &Handler{next: next} }
func (h *Handler) Invoke(ctx context.Context, in events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	body := []byte(in.Body)
	if in.IsBase64Encoded {
		var e error
		body, e = base64.StdEncoding.DecodeString(in.Body)
		if e != nil {
			return events.APIGatewayV2HTTPResponse{}, e
		}
	}
	req, e := http.NewRequestWithContext(ctx, in.RequestContext.HTTP.Method, "https://lambda.local"+in.RawPath, bytes.NewReader(body))
	if e != nil {
		return events.APIGatewayV2HTTPResponse{}, e
	}
	req.URL.RawQuery = in.RawQueryString
	for k, v := range in.Headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.next.ServeHTTP(w, req)
	hs := map[string]string{}
	for k, v := range w.Header() {
		if len(v) > 0 {
			hs[k] = v[0]
		}
	}
	return events.APIGatewayV2HTTPResponse{StatusCode: w.Code, Headers: hs, Body: w.Body.String()}, nil
}
