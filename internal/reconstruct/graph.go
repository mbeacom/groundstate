package reconstruct

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resourcegraph/armresourcegraph"
)

// Scope is where live resources are enumerated: resource groups in one
// subscription. An empty scope is refused, never widened.
type Scope struct {
	Subscription   string
	ResourceGroups []string
}

// Lister enumerates live resources in a scope.
type Lister interface {
	List(ctx context.Context, s Scope) ([]Live, error)
}

// NotEnumerated is what Resource Graph's resources table does not list.
// Addresses of these types show as missing, not as absent from Azure.
const NotEnumerated = "Resource Graph lists top-level resources and resource groups only: child resources (subnets, storage containers, Key Vault secrets/keys), role assignments and other extension resources are not enumerated, so their addresses show as missing"

var (
	rgNameRE = regexp.MustCompile(`^[-\w._()]{1,90}$`)
	subRE    = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// Query builds the Resource Graph query for s. Resource group names are
// validated against Azure's naming rules before they are quoted into KQL.
func Query(s Scope) (string, error) {
	if !subRE.MatchString(s.Subscription) {
		return "", fmt.Errorf("subscription %q is not a subscription ID", s.Subscription)
	}
	if len(s.ResourceGroups) == 0 {
		return "", errors.New("no resource groups in scope; reconstruct never scans a whole subscription")
	}
	var quoted []string
	for _, rg := range s.ResourceGroups {
		if !rgNameRE.MatchString(rg) || strings.HasSuffix(rg, ".") {
			return "", fmt.Errorf("resource group %q is not a valid resource group name", rg)
		}
		quoted = append(quoted, "'"+rg+"'")
	}
	in := strings.Join(quoted, ", ")
	return "resources" +
		" | where resourceGroup in~ (" + in + ")" +
		" | project id, name, resourceGroup, tags, kind, os = tostring(properties.storageProfile.osDisk.osType)" +
		" | union (resourcecontainers" +
		" | where type =~ 'microsoft.resources/subscriptions/resourcegroups' and name in~ (" + in + ")" +
		// kind is a KQL keyword: assigning it needs the bracketed form.
		" | project id, name, resourceGroup = '', tags, ['kind'] = '', os = '')" +
		" | order by id asc", nil
}

// Graph lists through Azure Resource Graph, read-only.
type Graph struct {
	Cred    azcore.TokenCredential
	Options *arm.ClientOptions
	// Page is the page size (default 1000, the service maximum).
	Page int32
}

// List implements Lister. It returns an error rather than a partial list
// if Resource Graph reports a truncated result.
func (g Graph) List(ctx context.Context, s Scope) ([]Live, error) {
	q, err := Query(s)
	if err != nil {
		return nil, err
	}
	c, err := armresourcegraph.NewClient(g.Cred, g.Options)
	if err != nil {
		return nil, err
	}
	page := g.Page
	if page <= 0 {
		page = 1000
	}
	var out []Live
	var skip *string
	var total *int64
	for i := 0; ; i++ {
		if i > 10000 {
			return nil, errors.New("resource graph: too many pages")
		}
		resp, err := c.Resources(ctx, armresourcegraph.QueryRequest{
			Query:         to.Ptr(q),
			Subscriptions: []*string{to.Ptr(s.Subscription)},
			Options: &armresourcegraph.QueryRequestOptions{
				ResultFormat: to.Ptr(armresourcegraph.ResultFormatObjectArray),
				Top:          to.Ptr(page),
				SkipToken:    skip,
			},
		}, nil)
		if err != nil {
			var re *azcore.ResponseError
			if errors.As(err, &re) {
				return nil, fmt.Errorf("resource graph: HTTP %d %s", re.StatusCode, re.ErrorCode)
			}
			return nil, errors.New("resource graph: request failed")
		}
		rows, err := Rows(resp.Data)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
		if total == nil {
			total = resp.TotalRecords
		}
		if resp.SkipToken == nil || *resp.SkipToken == "" {
			if resp.ResultTruncated != nil && *resp.ResultTruncated == armresourcegraph.ResultTruncatedTrue {
				return nil, errors.New("resource graph: result truncated")
			}
			// A dropped page would make a name look unique in scope, so the
			// row count must equal what the service says it holds.
			if total != nil && int64(len(out)) != *total {
				return nil, fmt.Errorf("resource graph: got %d rows, service reported %d", len(out), *total)
			}
			return out, nil
		}
		skip = resp.SkipToken
	}
}

// Rows decodes an objectArray result. Only identifying fields are kept.
func Rows(data any) ([]Live, error) {
	arr, ok := data.([]any)
	if !ok {
		return nil, errors.New("resource graph: unexpected result format")
	}
	var out []Live
	for _, r := range arr {
		m, ok := r.(map[string]any)
		if !ok {
			return nil, errors.New("resource graph: unexpected row")
		}
		str := func(k string) string { s, _ := m[k].(string); return s }
		l := Live{ID: str("id"), Name: str("name"), ResourceGroup: str("resourceGroup"), Kind: str("kind"), OSType: str("os")}
		if l.ID == "" {
			return nil, errors.New("resource graph: row without id")
		}
		if tags, ok := m["tags"].(map[string]any); ok {
			l.Tags = map[string]string{}
			for k, v := range tags {
				if s, ok := v.(string); ok {
					l.Tags[k] = s
				}
			}
		}
		out = append(out, l)
	}
	return out, nil
}
