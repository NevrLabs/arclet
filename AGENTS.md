# arclet

The code is the documentation. Decisions live in the code, its tests and commit messages; there are no ADRs. Explain a non-obvious choice in a comment next to the code it governs. Keep spike evidence (script, raw log, results) together under `docs/spikes/<date>-<topic>/`. Measured numbers only: label anything unmeasured.

Heavy builds/tests run on the MacBook (shared lock `~/.cache/hermes-verification.lock`), not on Terminus. Every design change gets an independent reviewer agent.
