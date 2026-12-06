package s3store

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTenantPolicy_ConfinedToPrefix(t *testing.T) {
	raw, err := TenantPolicy("dev-kubeopera-data-artifacts", "tenants/tenant-a/")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Statement []struct {
			Action    []string
			Resource  []string
			Condition map[string]map[string][]string
		}
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	const arn = "arn:aws:s3:::dev-kubeopera-data-artifacts/"
	own := map[string]bool{arn + "tenants/tenant-a/*": true, arn + "ml/tenant-a/*": true, arn + "models/tenant-a/*": true}
	for _, st := range doc.Statement {
		writes := false
		for _, a := range st.Action {
			writes = writes || a == "s3:PutObject" || a == "s3:DeleteObject"
		}
		for _, r := range st.Resource {
			if strings.Contains(r, "/") && !own[r] {
				t.Fatalf("object resource outside the tenant's prefixes: %s", r)
			}
			// Registered models are immutable to the tenant: only
			// workflow-manager writes models/.
			if writes && strings.Contains(r, "/models/") {
				t.Fatalf("tenant can write its model registry: %v", st)
			}
		}
		for _, a := range st.Action {
			if a == "s3:ListBucket" {
				for _, p := range st.Condition["StringLike"]["s3:prefix"] {
					if !strings.HasSuffix(p, "/tenant-a/*") {
						t.Fatalf("ListBucket not limited to the tenant's prefixes: %v", st.Condition)
					}
				}
			}
			if a == "s3:*" || strings.HasPrefix(a, "iam:") {
				t.Fatalf("over-broad action %s", a)
			}
		}
	}
}

func TestUserName(t *testing.T) {
	if got := UserName("dev-kd", "kubeopera-data-tenant-a"); got != "dev-kd-tenant-a" {
		t.Fatalf("got %s", got)
	}
	long := "kubeopera-data-" + strings.Repeat("a", 48)
	if got := UserName("dev-kd", long); len(got) > 64 || !strings.HasPrefix(got, "dev-kd-") {
		t.Fatalf("got %s (%d chars)", got, len(got))
	}
}
