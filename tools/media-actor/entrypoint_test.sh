#!/bin/sh
# Self-check for the media-actor entrypoint dispatch (ISI-8152 + ISI-8360/WS-2).
# No framework: stub `node` on PATH so `exec node <script>` is captured, then
# assert each ACTOR_SKILL routes to the right generator (graphic / video) and an
# unknown skill fails closed (exit 2). Run: sh tools/media-actor/entrypoint_test.sh
set -eu

HERE=$(CDPATH= cd "$(dirname "$0")" && pwd)
ENTRY="$HERE/entrypoint.sh"

# Stub `node` that just echoes the script it was asked to run, so we observe the
# entrypoint's dispatch target without a real Node runtime or generator file.
STUB=$(mktemp -d)
trap 'rm -rf "$STUB"' EXIT
cat >"$STUB/node" <<'EOF'
#!/bin/sh
echo "NODE:$*"
EOF
chmod +x "$STUB/node"

run() { # run <ACTOR_SKILL>  -> prints captured output, sets RC
	set +e
	OUT=$(ACTOR_SKILL="$1" PATH="$STUB:$PATH" sh "$ENTRY" </dev/null 2>&1)
	RC=$?
	set -e
}

fail() { echo "FAIL: $1" >&2; exit 1; }

# graphic → graphic-designer/generate.mjs
run graphic
[ "$RC" -eq 0 ] || fail "graphic exit=$RC (want 0): $OUT"
echo "$OUT" | grep -q "NODE:graphic-designer/generate.mjs" || fail "graphic target: $OUT"

# video-designer → video-designer/generate.mjs (the WS-3 generator entrypoint)
run video-designer
[ "$RC" -eq 0 ] || fail "video-designer exit=$RC (want 0): $OUT"
echo "$OUT" | grep -q "NODE:video-designer/generate.mjs" || fail "video target: $OUT"

# unknown skill → fail closed (exit 2), never a silent exit 0
run bogus-skill
[ "$RC" -eq 2 ] || fail "unknown skill exit=$RC (want 2): $OUT"

echo "ok: entrypoint dispatch (graphic, video-designer, fail-closed)"
