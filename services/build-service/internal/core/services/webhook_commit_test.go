package services

import "testing"

func TestGitlabHeadCommit(t *testing.T) {
	commits := []gitlabCommit{{ID: "old", Message: "first"}, {ID: "mid"}, {ID: "new", Message: "latest"}}

	if got := gitlabHeadCommit("new", commits); got.ID != "new" || got.Message != "latest" {
		t.Errorf("by checkout_sha = %+v", got)
	}
	if got := gitlabHeadCommit("", commits); got.ID != "new" {
		t.Errorf("without checkout_sha = %+v, want the last (newest) commit", got)
	}
	if got := gitlabHeadCommit("beyond-the-list", commits); got.ID != "beyond-the-list" {
		t.Errorf("checkout_sha outside the capped list = %+v", got)
	}
}
