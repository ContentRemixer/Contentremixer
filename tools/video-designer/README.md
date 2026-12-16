# video-designer runtime

ffmpeg pipeline for the [`video-designer` skill](../../skills/video-designer/SKILL.md)
(ISI-7396, parent ISI-7389 §7). Assembles a finished, captioned, brand-titled
video from demo-recorder clips in **one ffmpeg pass** (the only re-encode is the
final master — no generation loss).

## Run

```sh
# inside the media-actor image (ffmpeg on PATH):
node assemble.mjs examples/otel-quickstart.mjs \
  --slug otel-quickstart --platform youtube-video \
  --content-root /artifacts --asset-root /artifacts
```

Produces `content/videos/<year>/<slug>/{video.mp4, poster.jpg, captions.<ext>, meta.yaml}`.

- `--content-root` — where deliverables land (the content checkout).
- `--asset-root` — base for `file:` paths in the manifest (usually the same).
- `--platform` / `--slug` — override the manifest fields.

Env: `FFMPEG_BIN` (default `ffmpeg`), `FONT_FILE` (drawtext font; falls back to
DejaVu/Liberation baked into the image).

## Media-actor skill entrypoint (`generate.mjs`, ISI-8363 / WS-3)

`generate.mjs` is the `video-designer)` branch of the media-actor image
entrypoint. It is the **brief→manifest adapter**: it reads the actor work-order
env (`WORKORDER_NOTES` brief/anchor/feedback, `WORKORDER_OUTPUT_FORMAT`),
synthesizes a Shape (i) edit manifest (generated intro/outro stings + a title
card + a lower-third — **no source footage**), drives `assemble.mjs` to render
the mp4, then publishes the asset and POSTs the URL to
`SUBSTRATE_RESULT_ENDPOINT` — **report-then-exit, fail-closed**, exactly like the
graphic skill's `generate.mjs`. Any failure exits non-zero and reports nothing.

```sh
# the image entrypoint runs this with the actor env:
ACTOR_SKILL=video-designer node video-designer/generate.mjs
```

Caps: duration (`MAX_DURATION_SEC`, and the platform preset's `maxSec`) and
resolution (`MAX_PIXELS`) are enforced at synthesis (`lib/manifest.mjs`); the
rendered byte size (`MAX_VIDEO_BYTES`) is enforced before publish
(`lib/publish.mjs`). Default `ASSET_SINK=data` inlines the mp4 as a
`data:video/mp4` URL; `ASSET_SINK=git` commits to a public repo instead.

## Layout

| file | role |
|------|------|
| `assemble.mjs` | orchestrator + CLI + the pure `buildGraph` composer |
| `generate.mjs` | media-actor `video-designer` skill entrypoint (brief→manifest adapter, fail-closed) |
| `lib/manifest.mjs` | pure brief→edit-manifest synthesis + duration/resolution caps |
| `lib/publish.mjs` | asset hosting (data/git sink) + result report + byte cap |
| `lib/presets.mjs` | platform presets, brand palette, loudness, font resolve |
| `lib/ffgraph.mjs` | pure filtergraph / ffmpeg-arg builders |
| `lib/captions.mjs` | pre-roll offset + SRT/VTT cue re-timing |
| `examples/` | example edit manifests |
| `assemble.test.mjs` | `node --test` — assembler contract tests, no real ffmpeg |
| `generate.test.mjs` | `node --test` — synthesis + fail-closed lifecycle, no ffmpeg/network |

## Test

```sh
node --test
```

The pipeline builders are pure (strings in, strings out), so the tests assert the
filtergraph shape and the encode footguns (CFR not `-vsync`, R128 loudnorm,
ducking wiring) without spawning ffmpeg. The committed `sample/` directory is a
real assembly produced by this tool (see `sample/README.md`).

## No runtime deps

Node 20+ and `ffmpeg` on PATH — both baked into the media-actor image. Nothing to
`npm install`; the Dockerfile copies the source as-is.
