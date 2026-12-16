#!/bin/sh
# media-actor image entrypoint — dispatch on ACTOR_SKILL (ISI-8152).
#
# WHY this exists: the substrate K8sRuntime.Spawn (app/internal/substrate/
# runtime.go) sets NO container Command — the pod runs the image ENTRYPOINT with
# the actor env (ACTOR_ID, ACTOR_SKILL, WORKORDER_*, SUBSTRATE_RESULT_*). So the
# per-skill dispatch MUST live in the image. The legacy mediajob launcher path
# instead sets an explicit k8s `command:` per skill, which OVERRIDES this
# ENTRYPOINT entirely — so that path keeps working untouched.
#
# Contract:
#   - args given (launcher override or ad-hoc `docker run <img> node x.mjs`):
#       exec them verbatim — never second-guess an explicit command.
#   - no args + ACTOR_SKILL=graphic        : run the graphic skill (ISI-8152).
#   - no args + ACTOR_SKILL=video-designer : run the video generator (ISI-8360).
#   - no args + no ACTOR_SKILL             : drop to a shell (ad-hoc / `docker run`).
#   - no args + unknown ACTOR_SKILL        : fail closed (exit 2) — never silently
#       exit 0, which would strand the actor at succeeded/nil → ErrNoAsset.
set -eu

if [ "$#" -gt 0 ]; then
	exec "$@"
fi

case "${ACTOR_SKILL:-}" in
graphic)
	exec node graphic-designer/generate.mjs
	;;
video-designer)
	# The Video Creator media skill (ISI-8354 §5 WS-2). It runs the WS-3
	# generator (ISI-8363) — the brief→manifest adapter that synthesizes an edit
	# manifest and drives video-designer/assemble.mjs, then publishes the mp4 and
	# POSTs the result (report-then-exit, fail-closed) exactly like the graphic
	# skill's generate.mjs. The generator entrypoint is video-designer/generate.mjs
	# (the WS-3 deliverable baked at /opt/media/video-designer by Dockerfile.media).
	exec node video-designer/generate.mjs
	;;
"")
	echo "[media-actor entrypoint] no ACTOR_SKILL and no command; dropping to shell" >&2
	exec bash
	;;
*)
	echo "[media-actor entrypoint] unknown ACTOR_SKILL='${ACTOR_SKILL}' and no command given" >&2
	exit 2
	;;
esac
