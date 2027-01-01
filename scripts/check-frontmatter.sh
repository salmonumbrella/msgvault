#!/usr/bin/env bash
set -euo pipefail

# Include staged additions locally. In CI the checkout is the proposed merge.
base=$(git rev-parse --verify --end-of-options "${FRONTMATTER_BASE-HEAD}^{commit}")
paths=$(mktemp)
trap 'rm -f "$paths"' EXIT
git diff --name-only --diff-filter=ACMR -z "$base" -- ':(icase)*.md' > "$paths"
[[ -s "$paths" ]] || exit 0

if ! xargs -0 go run go.kenn.io/kit/cmd/kennlint@v0.71.0 frontmatter \
  -changed "$base" \
  -exclude cmd/msgvault/cmd/quickstart.md \
  -exclude docs/fixtures/README.template.md \
  -exclude internal/skills/testdata/feedback-lifecycle.md \
  -exclude 'docs/changelog.d/**' -- < "$paths"; then
  echo 'Add the required OKF header or advance generated.at for meaningful edits. See https://github.com/kenn-io/kit/blob/main/docs/adopting-docs.md' >&2
  exit 1
fi
