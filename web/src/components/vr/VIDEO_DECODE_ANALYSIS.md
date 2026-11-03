# Video Decode Analysis (Quest-class displays)

Aggregated, spec-only analysis of why certain encodings are harder to decode
on Quest 2 (Snapdragon XR2). Contains no filenames, scene identifiers, or
session identifiers — only encoding specs and aggregate measurements.

## Decode ceiling

Quest 2's XR2 hardware HEVC decoder is officially specified around the
4K@120 / 8K@30 class (both ≈ 1.0 Gpx/s of full-frame luma). Anything above
that sustained rate decodes under real-time pressure: the browser stops
dropping frames (hardware still decodes them) but presents them late, at a
lower effective cadence.

HEVC level_idc reference for this analysis:

| level_idc | class | sustained full-frame rate |
|-----------|-------|---------------------------|
| 153 (5.1) | 4K60 / 8K30 main-tier | ≈ 0.5–1.0 Gpx/s |
| 180 (6.0) | 8K30 | ≈ 1.0 Gpx/s |
| 183 (6.1) | 8K60 | ≈ 2.0 Gpx/s |
| 186 (6.2) | 8K120 | ≈ 4.0 Gpx/s |

## Decode work by full-frame spec

SBS/180 streams decode the whole side-by-side frame (both eye halves) as one
texture, so load scales with the full-frame pixel count, not per-eye.

| full frame | fps | px/s | vs. XR2 ceiling |
|------------|-----|------|-----------------|
| 8192×4096 | 60 | 2.01 G | 2.0× (heavy) |
| 7680×3840 | 60 | 1.77 G | 1.8× (heavy) |
| 6144×3072 | 60 | 1.13 G | 1.1× (marginal) |
| 5760×2880 | 60 | 1.00 G | ~1.0× (at the edge) |
| 5120×2560 | 60 | 0.79 G | 0.8× (headroom) |
| 4096×2048 | 60 | 0.50 G | 0.5× (safe) |
| 8192×4096 | 90 | 3.02 G | 3.0× (brutal) |

Rule of thumb: 2 Gpx/s (8K@60, i.e. "4096p" nominal height) is the breakpoint;
6K-class full frames (6144×3072, "3072p") land right on the ceiling.

## Observed aggregate measurements

A single V3 telemetry session (8K-class HEVC, 8192×4096 @60, ~60 Mbps, 180°,
Main profile, 8-bit, L6.1, bt709) — the only session captured so far with V3
performance samples:

| aggregate (steady-state playing windows) | value |
|------------------------------------------|-------|
| XR callback rate (session requested 120 Hz) | ~54–57 Hz (cannot sustain 60) |
| Video presented frame rate (source 60 fps) | ~37–46 fps (0.75× of source) |
| Browser decode→present pipeline (per-frame mean) | ~0.15 s (up to ~0.37 s in the first window) |
| Decoder dropped frames | 0 (hardware kept decoding; frames presented late) |

Sample size is one session; treat the exact numbers as directional. No
cross-codec comparison is possible yet. Encoding-level metadata (codec profile,
level, bit depth, pixel format, colour transfer) is now captured at scan time
and attached to every finalized telemetry report by file id, so subsequent
sessions will accumulate the evidence needed to separate codec/level effects
from pure resolution effects.

## Library encoding-policy findings

A header-only ffprobe sweep of the library (all 50/60 fps unless noted) shows
effectively one encoding family:

- Predominantly HEVC Main, 8-bit (yuv420p), bt709 (SDR), declared **L6.1** at
  every 6K–8K tier (6144×3072, 7680×3840, 8000×4000, 8192×4096, 180° SBS and
  fisheye), 52–95 Mbps at 8K, 22 Mbps at 7.7K, 30–38 Mbps at 6K, ~30 Mbps
  fisheye.
- A thin minority of H.264 High 8-bit files (8K60 L6.1, 5.8K×2.9K60 L6.0),
  ~30 Mbps.
- One 10-bit (yuv420p10le) HEVC Main10 L6.1 8K60 file.
- One 8K@90 HEVC file (≈3 Gpx/s — highest sustained decode work in the
  library, never measured).

Consequences:

- Codec choice is nearly constant (HEVC); bit depth/HDR nearly constant
  (8-bit SDR). Resolution × fps is therefore the dominant decode-cost variable.
- The uniform L6.1 declaration means 60 fps 8K and even 6K-class files are
  individually beyond the XR2 sustained decode ceiling; the practical divider
  is full-frame pixel rate, not the studio "p" marketing label.

## Future low-res proxy guidance (not yet implemented)

If an on-demand or background transcode is ever added, the target should stay
below ~1.0 Gpx/s with margin:

- **5120×2560 @60 (recommended default)** — 0.79× ceiling, ≈2.5× less decode
  work than 8K, per-eye 2560² still supersamples a Quest-2 panel.
- 6144×3072 @60 ("3072p") — 1.1× ceiling; likely still marginal at 60 fps.
- 4096×2048 @60 — 0.5× ceiling; very safe, noticeably softer per eye.
- Encode as HEVC Main, 8-bit, `hvc1`, keep source fps and audio; H.264 is a
  fallback only where HEVC decode is unavailable.

## Reproduction

- Measurements: WebXR V3 telemetry sessions finalized on the server (final
  reports under the telemetry data dir `telemetry/playback/sessions/<id>/`);
  decode→present values come from per-frame `VideoFrame` processing time.
- Specs: `ffprobe -show_format -show_streams` on library files (header-only;
  profile/level/pix_fmt/bits_per_raw_sample/color_transfer).
- The server now stores profile/level/bit-depth/pix_fmt/colour-transfer per
  file at scan time and enriches telemetry final reports with them. Files that
  predate the columns are backfilled by the next rescan (the scan probes every
  video file).

## Caveats

- Single-session aggregate above; treat as a strong directional signal.
- NFS-served media and LAN throughput were not measured; decode pressure here
  is computed from full-frame pixel rate and observed pipeline latency.
