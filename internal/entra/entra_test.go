package entra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

const marker = "MARKER-SECRET-77"

type fakeDir []App

func (f fakeDir) Applications(context.Context) ([]App, error) { return f, nil }

type fakeIDs []Identity

func (f fakeIDs) List(context.Context) ([]Identity, error) { return f, nil }

func TestScan(t *testing.T) {
	dir := fakeDir{
		{ObjectID: "o1", AppID: "a1", DisplayName: "tf-prod", FICs: []FIC{
			{Name: "hcp-plan", Issuer: "https://app.terraform.io", Subject: "organization:contoso:project:p:workspace:payments-prod:run_phase:plan"},
			{Name: "gh", Issuer: "https://token.actions.githubusercontent.com", Subject: "repo:c/r:ref:refs/heads/main"},
		}, Creds: []Cred{{Kind: "password", KeyID: "k1", EndDateTime: "2027-01-01T00:00:00Z"}}},
		{ObjectID: "o2", AppID: "a2", DisplayName: "tfe-app", FICs: []FIC{{Name: "tfe", Issuer: "https://TFE.example.com/", Subject: ""}}},
		{ObjectID: "o3", AppID: "a3", DisplayName: "unrelated", FICs: []FIC{{Name: "gh", Issuer: "https://token.actions.githubusercontent.com"}}, Creds: []Cred{{Kind: "password", KeyID: "k3"}}},
		{ObjectID: "o4", AppID: "A4", DisplayName: "secret-sp", Creds: []Cred{{Kind: "certificate", KeyID: "k4"}}},
	}
	ids := fakeIDs{{ResourceID: "/subscriptions/s/resourceGroups/rg/providers/Microsoft.ManagedIdentity/userAssignedIdentities/mi", Name: "mi", ClientID: "c-mi",
		FICs: []FIC{{Name: "hcp-apply", Issuer: "https://app.terraform.io/", Subject: "organization:contoso:project:p:workspace:other:run_phase:apply"}}}}
	r, err := Scan(context.Background(), dir, ids, Options{
		Issuers:    []string{HCPIssuer, "https://tfe.example.com"},
		Workspaces: []string{"payments-prod"},
		ClientIDs:  []string{"a4", "missing"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tr := range r.Trusts {
		got = append(got, tr.OwnerKind+":"+tr.Owner+":"+tr.Credential.Name+":"+strings.Join(tr.Workspaces, ","))
	}
	if strings.Join(got, " ") != "managed-identity:mi:hcp-apply: app:tf-prod:hcp-plan:payments-prod app:tfe-app:tfe:" {
		t.Fatalf("trusts = %v", got)
	}
	if !strings.Contains(r.Trusts[2].Action, "claims-matching") {
		t.Errorf("tfe trust action = %q", r.Trusts[2].Action)
	}
	var apps []string
	for _, a := range r.Apps {
		apps = append(apps, fmt.Sprintf("%s:%d", a.App, len(a.Creds)))
	}
	if strings.Join(apps, " ") != "tf-prod:1 tfe-app:0 secret-sp:1" {
		t.Fatalf("apps = %v", apps)
	}
	if len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "missing") {
		t.Fatalf("notes = %v", r.Notes)
	}
}

type staticCred struct{}

func (staticCred) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "tok", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

// The Graph client pages, never decodes secret hints or key material, and
// never quotes an error body.
func TestGraphApplications(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		if !strings.Contains(r.URL.RawQuery, "expand=federatedIdentityCredentials") {
			w.WriteHeader(400)
			return
		}
		page := map[string]any{"value": []any{map[string]any{
			"id": "o1", "appId": "a1", "displayName": "tf-prod",
			"passwordCredentials":          []any{map[string]any{"keyId": "k1", "hint": marker, "secretText": marker, "endDateTime": "2027-01-01T00:00:00Z"}},
			"keyCredentials":               []any{map[string]any{"keyId": "k2", "key": marker}},
			"federatedIdentityCredentials": []any{map[string]any{"name": "hcp", "issuer": HCPIssuer, "subject": "s", "audiences": []string{"api://AzureADTokenExchange"}}},
		}}}
		if r.URL.Query().Get("page") == "" {
			page["@odata.nextLink"] = srv.URL + "/v1.0/applications?page=2&$expand=federatedIdentityCredentials"
		}
		json.NewEncoder(w).Encode(page)
	}))
	defer srv.Close()
	g := Graph{Cred: staticCred{}, HTTP: srv.Client(), Base: srv.URL + "/v1.0"}
	apps, err := g.Applications(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 2 || len(apps[0].Creds) != 2 || apps[0].FICs[0].Issuer != HCPIssuer {
		t.Fatalf("apps = %+v", apps)
	}
	b, _ := json.Marshal(apps)
	if strings.Contains(string(b), marker) {
		t.Fatalf("decoded secret material: %s", b)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		fmt.Fprint(w, marker)
	}))
	defer bad.Close()
	_, err = Graph{Cred: staticCred{}, HTTP: bad.Client(), Base: bad.URL}.Applications(context.Background())
	if !errors.Is(err, ErrGraph) || strings.Contains(err.Error(), marker) || !strings.Contains(err.Error(), "403") {
		t.Fatalf("err = %v", err)
	}

	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"value":[],"@odata.nextLink":"https://attacker.example/steal"}`)
	}))
	defer evil.Close()
	if _, err := (Graph{Cred: staticCred{}, HTTP: evil.Client(), Base: evil.URL}).Applications(context.Background()); err == nil {
		t.Fatal("followed a nextLink to another host (would send the token)")
	}
}
