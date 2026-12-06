#!/usr/bin/env bash
# Fail if a compiled binary (ELF, PE or Mach-O) is committed.
set -euo pipefail
found=0
while IFS= read -r -d '' f; do
  [[ -f "$f" ]] || continue
  magic=$(head -c 4 "$f" | od -An -tx1 | tr -d ' \n')
  case "$magic" in
    7f454c46|4d5a*|cffaedfe|feedfacf|cafebabe)
      echo "::error file=$f::compiled binary committed"; found=1 ;;
  esac
done < <(git ls-files -z)
exit $found
