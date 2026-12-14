package reconstruct

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

type staticCred struct{}

func (staticCred) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "tok", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

// pages serves Resource Graph responses in order and records each request.
type pages struct {
	t     *testing.T
	resps []map[string]any
	seen  []map[string]any
}

func (p *pages) Do(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "/providers/Microsoft.ResourceGraph/resources") {
		p.t.Errorf("unexpected request %s %s", r.Method, r.URL)
	}
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	p.seen = append(p.seen, body)
	resp := p.resps[len(p.seen)-1]
	b, _ := json.Marshal(resp)
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(b)), Request: r}, nil
}

func row(name string) map[string]any {
	return map[string]any{"id": rgID("rg") + "/providers/Microsoft.KeyVault/vaults/" + name, "name": name, "resourceGroup": "rg"}
}

func listWith(t *testing.T, resps ...map[string]any) ([]Live, *pages, error) {
	p := &pages{t: t, resps: resps}
	g := Graph{Cred: staticCred{}, Page: 1, Options: &arm.ClientOptions{ClientOptions: policy.ClientOptions{Transport: p, Retry: policy.RetryOptions{MaxRetries: -1}}}}
	out, err := g.List(context.Background(), Scope{Subscription: "00000000-0000-0000-0000-000000000000", ResourceGroups: []string{"rg"}})
	return out, p, err
}

func TestGraphListPages(t *testing.T) {
	out, p, err := listWith(t,
		map[string]any{"totalRecords": 2, "count": 1, "data": []any{row("a")}, "$skipToken": "next", "resultTruncated": "false"},
		map[string]any{"totalRecords": 2, "count": 1, "data": []any{row("b")}, "resultTruncated": "false"},
	)
	if err != nil || len(out) != 2 || out[1].Name != "b" {
		t.Fatalf("%v %+v", err, out)
	}
	opts, _ := p.seen[1]["options"].(map[string]any)
	if opts["$skipToken"] != "next" {
		t.Fatalf("skip token not carried: %v", p.seen[1])
	}
	if subs, _ := p.seen[0]["subscriptions"].([]any); len(subs) != 1 {
		t.Fatalf("subscriptions = %v", p.seen[0]["subscriptions"])
	}
}

func TestGraphListRefusesPartialResults(t *testing.T) {
	if _, _, err := listWith(t, map[string]any{"totalRecords": 3, "count": 1, "data": []any{row("a")}, "resultTruncated": "true"}); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("truncated: %v", err)
	}
	if _, _, err := listWith(t, map[string]any{"totalRecords": 2, "count": 1, "data": []any{row("a")}, "resultTruncated": "false"}); err == nil || !strings.Contains(err.Error(), "reported 2") {
		t.Fatalf("short count: %v", err)
	}
}
