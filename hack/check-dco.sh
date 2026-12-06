#!/usr/bin/env bash
# Fail if any non-merge commit in BASE..HEAD lacks a Signed-off-by line
# (Developer Certificate of Origin). Commits by GitHub bots are skipped.
#   hack/check-dco.sh BASE HEAD
set -euo pipefail
base="${1:?base}" head="${2:?head}"
missing=0
while read -r sha; do
  author=$(git log -1 --format='%an <%ae>' "$sha")
  [[ "$author" == *"[bot]"* ]] && continue
  if ! git log -1 --format='%B' "$sha" | grep -qiE '^Signed-off-by: .+ <.+>'; then
    echo "::error::commit $(git log -1 --format='%h %s' "$sha") has no Signed-off-by line"
    missing=$((missing + 1))
  fi
done < <(git rev-list --no-merges "$base..$head")
if [[ $missing -gt 0 ]]; then
  echo "$missing commit(s) not signed off. Run: git rebase --signoff $base && git push --force-with-lease"
  echo "See CONTRIBUTING.md (Sign your commits)."
  exit 1
fi
echo "all commits signed off"
