#!/usr/bin/env bash
# One-command demo: build mergecheck, create a throwaway repo in which two
# branches each pass alone but break when combined, and show the verdict.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$here"

make -s build

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
repo="$tmp/repo"
mkdir -p "$repo"
cd "$repo"

git init -q -b main
git config user.email demo@local
git config user.name demo

cat > go.mod <<'EOF'
module demo

go 1.27
EOF
cat > main.go <<'EOF'
package main

func main() {}
EOF
cat > lib.go <<'EOF'
package main

func helper() string { return "hi" }
EOF
cat > app.go <<'EOF'
package main

func app() string { return "app" }
EOF
cat > .mergecheck.toml <<'EOF'
test = "make test"
EOF
printf 'test:\n\t@if go build ./... 2>build.err; then echo "ok - TestBuild"; else echo "--- FAIL: TestBuild"; cat build.err; exit 1; fi\n' > Makefile
git add -A && git commit -qm base

# feat-a starts calling helper(); feat-b removes helper(). Each is fine alone.
git checkout -qb feat-a
cat > app.go <<'EOF'
package main

func app() string { return helper() }
EOF
git commit -qam "feat-a: call helper()"

git checkout -qb feat-b main
cat > lib.go <<'EOF'
package main
EOF
git commit -qam "feat-b: remove helper()"

git checkout -q main

set +e
echo "=== feat-a alone ==="
"$here/bin/mergecheck" feat-a --no-color
echo "exit: $?"
echo
echo "=== feat-b alone ==="
"$here/bin/mergecheck" feat-b --no-color
echo "exit: $?"
echo
echo "=== feat-a + feat-b ==="
"$here/bin/mergecheck" feat-a feat-b --no-color
echo "exit: $?"
