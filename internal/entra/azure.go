package entra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/msi/armmsi"
)

// GraphBase is the Microsoft Graph v1.0 endpoint (public cloud).
const GraphBase = "https://graph.microsoft.com/v1.0"

// Graph lists app registrations through Microsoft Graph, read-only. It is a
// single paged GET: the documented `$expand=federatedIdentityCredentials`
// on /applications returns every app's federated credentials in one walk.
type Graph struct {
	Cred azcore.TokenCredential
	HTTP *http.Client
	Base string // GraphBase unless testing
	// PageSize is $top (default 100).
	PageSize int
}

// The wire types name only metadata. passwordCredentials.hint (the first
// three characters of the secret), secretText and keyCredentials.key are
// absent on purpose, so the decoder discards them.
type graphPage struct {
	Value []struct {
		ID                  string `json:"id"`
		AppID               string `json:"appId"`
		DisplayName         string `json:"displayName"`
		PasswordCredentials []struct {
			KeyID       string `json:"keyId"`
			DisplayName string `json:"displayName"`
			EndDateTime string `json:"endDateTime"`
		} `json:"passwordCredentials"`
		KeyCredentials []struct {
			KeyID       string `json:"keyId"`
			DisplayName string `json:"displayName"`
			EndDateTime string `json:"endDateTime"`
		} `json:"keyCredentials"`
		FederatedIdentityCredentials []FIC `json:"federatedIdentityCredentials"`
	} `json:"value"`
	NextLink string `json:"@odata.nextLink"`
}

// ErrGraph is returned for a non-200 Graph response. Bodies are not quoted.
var ErrGraph = errors.New("microsoft graph request failed")

// Applications walks every page.
func (g Graph) Applications(ctx context.Context) ([]App, error) {
	base := g.Base
	if base == "" {
		base = GraphBase
	}
	hc := g.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	q := url.Values{}
	q.Set("$select", "id,appId,displayName,passwordCredentials,keyCredentials")
	q.Set("$expand", "federatedIdentityCredentials")
	top := g.PageSize
	if top <= 0 {
		top = 100
	}
	q.Set("$top", fmt.Sprint(top))
	next := base + "/applications?" + q.Encode()
	var out []App
	for pages := 0; next != ""; pages++ {
		if pages > 10000 {
			return nil, fmt.Errorf("%w: too many pages", ErrGraph)
		}
		// Only follow nextLinks on the same host.
		if !strings.HasPrefix(next, base+"/") {
			return nil, fmt.Errorf("%w: unexpected nextLink host", ErrGraph)
		}
		tok, err := g.Cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{"https://graph.microsoft.com/.default"}})
		if err != nil {
			return nil, fmt.Errorf("get a Graph token (az login?): %w", err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok.Token)
		resp, err := hc.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrGraph, err)
		}
		var page graphPage
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			hint := ""
			if resp.StatusCode == http.StatusForbidden {
				hint = " (needs Application.Read.All or directory read access)"
			}
			return nil, fmt.Errorf("%w: HTTP %d%s", ErrGraph, resp.StatusCode, hint)
		}
		err = json.NewDecoder(resp.Body).Decode(&page)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%w: response does not decode", ErrGraph)
		}
		for _, v := range page.Value {
			a := App{ObjectID: v.ID, AppID: v.AppID, DisplayName: v.DisplayName, FICs: v.FederatedIdentityCredentials}
			for _, p := range v.PasswordCredentials {
				a.Creds = append(a.Creds, Cred{Kind: "password", KeyID: p.KeyID, DisplayName: p.DisplayName, EndDateTime: p.EndDateTime})
			}
			for _, k := range v.KeyCredentials {
				a.Creds = append(a.Creds, Cred{Kind: "certificate", KeyID: k.KeyID, DisplayName: k.DisplayName, EndDateTime: k.EndDateTime})
			}
			out = append(out, a)
		}
		next = page.NextLink
	}
	return out, nil
}

// ManagedIdentities lists user-assigned identities in one subscription
// with their federated credentials, through the official armmsi client.
type ManagedIdentities struct {
	Cred           azcore.TokenCredential
	SubscriptionID string
	Options        *arm.ClientOptions // nil for public cloud
}

// Scope names the subscription.
func (m ManagedIdentities) Scope() string { return "subscription " + m.SubscriptionID }

// List walks every identity and its federated credentials. An identity
// whose credentials can't be listed is noted and skipped.
func (m ManagedIdentities) List(ctx context.Context) ([]Identity, []string, error) {
	f, err := armmsi.NewClientFactory(m.SubscriptionID, m.Cred, m.Options)
	if err != nil {
		return nil, nil, err
	}
	var notes []string
	idc, ficc := f.NewUserAssignedIdentitiesClient(), f.NewFederatedIdentityCredentialsClient()
	var out []Identity
	pager := idc.NewListBySubscriptionPager(nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			if len(out) == 0 {
				return nil, notes, fmt.Errorf("list managed identities: %w", armError(err))
			}
			notes = append(notes, fmt.Sprintf("%s: listing stopped after %d identities: %v", m.Scope(), len(out), armError(err)))
			break
		}
		for _, id := range page.Value {
			if id == nil || id.ID == nil {
				continue
			}
			rid, err := arm.ParseResourceID(*id.ID)
			if err != nil {
				continue
			}
			ident := Identity{ResourceID: *id.ID, Name: rid.Name}
			if id.Properties != nil && id.Properties.ClientID != nil {
				ident.ClientID = *id.Properties.ClientID
			}
			fp := ficc.NewListPager(rid.ResourceGroupName, rid.Name, nil)
			for fp.More() {
				fpage, err := fp.NextPage(ctx)
				if err != nil {
					notes = append(notes, fmt.Sprintf("federated credentials of identity %s could not be listed: %v", *id.ID, armError(err)))
					break
				}
				for _, c := range fpage.Value {
					if c == nil || c.Properties == nil {
						continue
					}
					fic := FIC{}
					if c.Name != nil {
						fic.Name = *c.Name
					}
					if c.Properties.Issuer != nil {
						fic.Issuer = *c.Properties.Issuer
					}
					if c.Properties.Subject != nil {
						fic.Subject = *c.Properties.Subject
					}
					ident.FICs = append(ident.FICs, fic)
				}
			}
			out = append(out, ident)
		}
	}
	return out, notes, nil
}

// armError keeps the status code and error code of an ARM failure, not
// its body.
func armError(err error) error {
	var re *azcore.ResponseError
	if errors.As(err, &re) {
		return fmt.Errorf("HTTP %d %s", re.StatusCode, re.ErrorCode)
	}
	return errors.New("request failed")
}
