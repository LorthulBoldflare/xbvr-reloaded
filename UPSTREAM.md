# Upstream Integration Notes

## 2026-09 scraper backport

The scraper fixes through official upstream commit `dc8c9f04396cc9e6dde1b0f4600713673c3586ce` are backported semantically onto the fork's context-aware scraper implementation.

The inconsistency maintenance tool from upstream commit `c559e213c2412725fed424f1a6a7c59ee9b533c9` is deliberately excluded. Its broad API is not being adopted: existing code already prevents most new file-to-deleted-scene matches, while its remaining scene, tag, and actor count issues are underlying model invariants that should be fixed independently rather than through the upstream repair worker. Its same-site/same-title automatic rematch heuristic is also too weak for safe unattended use.

Changes to the legacy Vue UI and upstream's root JavaScript dependency files are intentionally excluded from this backport.
