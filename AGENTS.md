# Repository Guidelines for AI Agents

## README & Release Documentation Policy

- **Do NOT write changelogs, release notes, bugfix lists, or per-version history into `README.md`, `README.zh-CN.md`, or `README.ja.md`.**
- Release notes, patch summaries, and version-specific asset tables belong **exclusively** in `docs/releases/vX.Y.Z.md` and GitHub Releases.
- **Only** apply lightweight, surgical updates to the README files when there is a meaningful change to:
  - System architecture (e.g., new protocol, agent engine, security plane, or core component)
  - Deployment or installation workflows (e.g., installer flags, ports, service names, or package formats)
  - Supported platforms or major product capabilities
- Whenever an architectural or deployment update is made to one README, keep all three languages synchronized:
  - `README.md` (English — default)
  - `README.zh-CN.md` (Simplified Chinese)
  - `README.ja.md` (Japanese)
- Preserve the top **ZaKoAPI (`zakoapi.ai`)** spotlight section and top language switcher across all three README files unless explicitly instructed otherwise by the maintainer.
- Keep download filenames and release tag examples version-agnostic (`MewHub-<version>-...`, `vX.Y.Z`, `work-vX.Y.Z.N`) so routine releases never require editing the READMEs.
- Use GitHub-safe Markdown and HTML only (no inline CSS `style="..."` attributes; quote Mermaid node labels containing special characters).
