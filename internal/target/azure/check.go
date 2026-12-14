package azure

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
)

// Blob is one listed blob: its name and lease state, never its content.
type Blob struct {
	Name       string
	LeaseState string
}

// Lister is the only access target's check has to the storage account. It
// lists; it has no method that writes, leases or deletes, so the check is
// read-only by construction (spec §4.7).
type Lister interface {
	// List returns at most max blobs in container whose names start with
	// prefix, with their lease state.
	List(ctx context.Context, container, prefix string, max int32) ([]Blob, error)
}

// CheckOutcome is the result of a target check.
type CheckOutcome string

const (
	CheckOK      CheckOutcome = "ok"
	CheckBlocked CheckOutcome = "blocked"
	CheckFailed  CheckOutcome = "failed"
)

// CheckResult is value-free: names, booleans and a lease state.
type CheckResult struct {
	Outcome   CheckOutcome `json:"outcome"`
	Reason    string       `json:"reason,omitempty"`
	Container string       `json:"container"`
	Key       string       `json:"key"`
	// Listed is true when the container exists and the credential could
	// list its blobs (a data-plane read with Entra ID).
	Listed     bool     `json:"listed"`
	KeyExists  bool     `json:"keyExists"`
	KeyLease   string   `json:"keyLease,omitempty"`
	Unverified []string `json:"unverified"`
}

// unverified is what a list cannot prove, recorded on every result so the
// evidence never reads as more than it is.
var unverified = []string{
	"write and lease on the container (the backend needs Storage Blob Data Contributor or equivalent)",
	"access for the pipeline identity (target.identity.clientId); only the credential groundstate ran with was tested",
}

// Check lists the workspace's key in its container. A container that is
// missing or that the credential may not list blocks the workspace; an
// account that doesn't resolve blocks it too. Errors that say nothing about
// the target (no credential, a cancelled context, a transport failure) are
// returned as errors, so nothing is recorded for them.
func Check(ctx context.Context, l Lister, account, container, key string) (CheckResult, error) {
	r := CheckResult{Container: container, Key: key, Unverified: unverified}
	blobs, err := l.List(ctx, container, key, 1)
	if err != nil {
		var re *azcore.ResponseError
		var dns *net.DNSError
		switch {
		case bloberror.HasCode(err, bloberror.ContainerNotFound):
			r.Outcome, r.Reason = CheckBlocked, fmt.Sprintf("container %q does not exist in storage account %q; create it (provisioning is target --apply, M2)", container, account)
		case bloberror.HasCode(err, bloberror.AuthorizationPermissionMismatch):
			r.Outcome, r.Reason = CheckBlocked, fmt.Sprintf("the credential may not list blobs in %s/%s: grant a data-plane role such as Storage Blob Data Reader (the backend itself needs Storage Blob Data Contributor)", account, container)
		case bloberror.HasCode(err, bloberror.AuthorizationFailure):
			r.Outcome, r.Reason = CheckBlocked, fmt.Sprintf("storage account %q refused the request: a network rule (firewall, private endpoint) or missing data-plane role", account)
		case errors.As(err, &dns):
			r.Outcome, r.Reason = CheckBlocked, fmt.Sprintf("storage account %q does not resolve (%s.blob.core.windows.net); check target.backend.storageAccount", account, account)
		case errors.As(err, &re):
			// Status and code only: the response body is not echoed.
			code := re.ErrorCode
			if code == "" {
				code = http.StatusText(re.StatusCode)
			}
			r.Outcome, r.Reason = CheckFailed, fmt.Sprintf("list blobs in %s/%s: HTTP %d %s", account, container, re.StatusCode, code)
		default:
			return CheckResult{}, err
		}
		return r, nil
	}
	r.Outcome, r.Listed = CheckOK, true
	for _, b := range blobs {
		if b.Name == key {
			r.KeyExists, r.KeyLease = true, b.LeaseState
		}
	}
	return r, nil
}

// BlobLister lists blobs with azblob and an Entra ID credential.
type BlobLister struct{ client *azblob.Client }

// NewBlobLister builds a lister for the account's public-cloud blob
// endpoint. Shared keys and SAS are never used.
func NewBlobLister(account string, cred azcore.TokenCredential) (*BlobLister, error) {
	c, err := azblob.NewClient("https://"+account+".blob.core.windows.net/", cred, nil)
	if err != nil {
		return nil, err
	}
	return &BlobLister{client: c}, nil
}

// List reads one page of at most max blobs.
func (b *BlobLister) List(ctx context.Context, container, prefix string, max int32) ([]Blob, error) {
	p := b.client.NewListBlobsFlatPager(container, &azblob.ListBlobsFlatOptions{Prefix: &prefix, MaxResults: &max})
	page, err := p.NextPage(ctx)
	if err != nil {
		return nil, err
	}
	var out []Blob
	for _, it := range page.Segment.BlobItems {
		if it == nil || it.Name == nil {
			continue
		}
		bl := Blob{Name: *it.Name}
		if it.Properties != nil && it.Properties.LeaseState != nil {
			bl.LeaseState = string(*it.Properties.LeaseState)
		}
		out = append(out, bl)
	}
	return out, nil
}
