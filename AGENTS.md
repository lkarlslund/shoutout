# Project instructions

- Keep all checkouts, names, links, comparisons, and notes about other solutions inside the ignored `research/` directory. Do not mention those solutions in tracked code, comments, documentation, commit messages, or GitHub descriptions.
- Do not copy or vendor reference implementations into the project. Evaluate dependency and attribution requirements before adopting code.
- Deliver working playback, KDE output selection, configurable destinations, volume scaling, presets, and easy installation first. Optimize measured end-to-end latency after the functional baseline; latency targets must not block feature implementation.
- Go is the proposed language. Reconsider Rust only when measurements or integration requirements establish a concrete advantage.
- Distinguish planned behavior from implemented and hardware-tested behavior.
- Keep research local and untracked; never force-add it.

- Hardware testing: agent-run speaker tests keep receiver volume at or below 5% (0.05) by default, starting muted at 1%. A higher receiver or system volume is allowed when the user explicitly approves it for that test. In every case, verify the reported volume before non-silent playback, keep test signals attenuated, and restore the user's configured volumes afterwards. This is a testing restriction, NOT a product volume limit; the user can configure the full receiver range.
- Use native KDE device volume/mute and native KDE settings. Do not provide a web settings interface. Internal audio transport must not appear as a normal application in KDE's mixer.
