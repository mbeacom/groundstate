package azure

import (
	"context"
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
)

type fakeLister struct {
	blobs []Blob
	err   error
	calls []string
	max   int32
}

func (f *fakeLister) List(_ context.Context, c, p string, max int32) ([]Blob, error) {
	f.calls = append(f.calls, c+"/"+p)
	f.max = max
	return f.blobs, f.err
}

func respErr(status int, code string) error {
	return &azcore.ResponseError{StatusCode: status, ErrorCode: code}
}

func TestCheck(t *testing.T) {
	const key = "prod.terraform.tfstate"
	cases := []struct {
		name    string
		f       *fakeLister
		outcome CheckOutcome
		reason  string
		exists  bool
		lease   string
		wantErr bool
	}{
		{name: "empty container", f: &fakeLister{}, outcome: CheckOK},
		{name: "key present and leased", f: &fakeLister{blobs: []Blob{{Name: key, LeaseState: "leased"}}}, outcome: CheckOK, exists: true, lease: "leased"},
		{name: "only a longer name with the key as prefix", f: &fakeLister{blobs: []Blob{{Name: key + ".backup"}}}, outcome: CheckOK},
		{name: "container missing", f: &fakeLister{err: respErr(404, "ContainerNotFound")}, outcome: CheckBlocked, reason: "does not exist"},
		{name: "no data-plane role", f: &fakeLister{err: respErr(403, "AuthorizationPermissionMismatch")}, outcome: CheckBlocked, reason: "Storage Blob Data Reader"},
		{name: "network rule", f: &fakeLister{err: respErr(403, "AuthorizationFailure")}, outcome: CheckBlocked, reason: "network rule"},
		{name: "account does not resolve", f: &fakeLister{err: &net.DNSError{Err: "no such host", Name: "x", IsNotFound: true}}, outcome: CheckBlocked, reason: "does not resolve"},
		{name: "other service error", f: &fakeLister{err: respErr(500, "InternalError")}, outcome: CheckFailed, reason: "HTTP 500 InternalError"},
		{name: "service error without a code", f: &fakeLister{err: respErr(503, "")}, outcome: CheckFailed, reason: "HTTP 503 Service Unavailable"},
		{name: "credential or transport error", f: &fakeLister{err: errors.New("DefaultAzureCredential: no credential")}, wantErr: true},
		{name: "cancelled", f: &fakeLister{err: context.Canceled}, wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := Check(context.Background(), c.f, "stacct", "payments", key)
			if c.wantErr {
				if err == nil {
					t.Fatalf("want error, got %+v", r)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(c.f.calls) != 1 || c.f.calls[0] != "payments/"+key || c.f.max != 1 {
				t.Errorf("calls %v max %d: want one list of payments/%s, max 1", c.f.calls, c.f.max, key)
			}
			if r.Outcome != c.outcome || !strings.Contains(r.Reason, c.reason) {
				t.Errorf("outcome %q reason %q, want %q containing %q", r.Outcome, r.Reason, c.outcome, c.reason)
			}
			if (r.Outcome == CheckOK) != r.Listed {
				t.Errorf("listed %v for outcome %q", r.Listed, r.Outcome)
			}
			if r.KeyExists != c.exists || r.KeyLease != c.lease {
				t.Errorf("keyExists %v lease %q, want %v %q", r.KeyExists, r.KeyLease, c.exists, c.lease)
			}
			if len(r.Unverified) != 2 {
				t.Errorf("unverified %v: every result must say what a list cannot prove", r.Unverified)
			}
		})
	}
}

// The check is read-only by construction: the only storage access target
// has is List. A write, lease or delete method here is a design change.
func TestCheckIsReadOnlyByConstruction(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[Lister](), reflect.TypeFor[*BlobLister]()} {
		var names []string
		for i := 0; i < typ.NumMethod(); i++ {
			names = append(names, typ.Method(i).Name)
		}
		if !reflect.DeepEqual(names, []string{"List"}) {
			t.Errorf("%v methods %v, want only List", typ, names)
		}
	}
}
