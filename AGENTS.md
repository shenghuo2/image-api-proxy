# Repository Guidelines

This file applies to the entire repository.

## Branches & Worktrees

- `main`: official NovelAI Docker proxy mainline.
- `feature/new-api-upstream-accounts`: relay and Plana upstream compatibility release branch (docker `-relay-compat` tags).
- `feat/cloudflare-workers`: standalone Cloudflare Workers edition.
- Keep published branches and release tags immutable; never delete, rebase, force-push, or retag existing releases without explicit approval.

## Verification & Hygiene

- Before committing code changes, run `go test -race ./...`, `go vet ./...`, and `cd frontend && npm run build`.
- Never commit `.env`, SQLite/WAL state files, `data/`, `frontend/dist/`, `frontend/node_modules/`, or compiled `novelai-api-proxy` binaries.

<!-- git-conventions:start -->
## Git Commit Conventions

Follow these rules strictly for every commit (never bypass git hooks with `--no-verify` or `-n`, and never unset or override `core.hooksPath`):

### 1. Commit Message Format
- **Format**: `<type>(<scope>): <中文简述>` (`scope` is optional; append `!` before `:` for breaking changes; `Merge ` and `Revert ` headers are exempt).
- **Allowed `type`**:
  - `feat`: new feature
  - `fix`: bug fix
  - `docs`: documentation only
  - `style`: formatting/whitespace with no logic change
  - `refactor`: code restructuring without changing behavior
  - `perf`: performance improvement
  - `test`: adding or updating tests
  - `build`: build system or external dependencies
  - `ci`: CI/CD configuration or scripts
  - `chore`: tooling, config, or maintenance tasks
- **Language**: The subject description MUST be written in **Chinese** (containing Chinese characters), and any commit body SHOULD also be written in **Chinese**. Never append `Co-Authored-By:` or AI-attribution trailers.
- **Scope & Granularity**:
  - Use a concise lowercase module/area name matching `[a-z0-9_/-]+` (e.g., `auth`, `api/orders`, `web/dashboard`); omit `scope` for cross-cutting changes.
  - Keep **one logical change / one module per commit**; split unrelated changes into separate commits.
- **Examples**:
  - `feat(auth): 新增 OAuth2 登录回调与令牌刷新`
  - `fix(api/orders): 修复并发下单时的库存扣减竞态`
  - `refactor(storage): 抽离对象存储客户端初始化逻辑`
  - `docs: 补充本地调试与环境变量说明`

### 2. Staging & Hygiene Rules
- **Never stage**:
  - Runtime data, local secrets/credentials, plaintext keys/tokens, or generated/oversized artifacts (`*.db`, `*.sqlite*`, `*.log`, `.env*` except `.env.example`/`.env.sample`/`.env.template`, `*.pem`, `*.key`, `id_rsa`, `id_ed25519`, `node_modules/`, `.venv/`);
  - Temporary summary/report files (e.g., `*_SUMMARY.md`);
  - Merge conflict markers or unrelated unstaged edits in the working tree.
- **Code & comment hygiene** (on added/modified lines):
  - Keep inline code comments and log messages in **English** (adjust via `.githooks/config.json` if a repo explicitly uses another convention).
  - Update relevant docs and tests whenever public behavior, config, or APIs change.

### 3. Pre-Commit Verification
Before running `git commit`:
1. Run the project's formatter and linter on all staged/modified files and resolve all errors.
2. Run relevant unit/integration tests covering the changed modules.
3. Inspect `git status` and `git diff --cached` to confirm only intended files are staged.

### 4. Local Hook Enforcement
Versioned hooks live in `.githooks/`. Enable them in any fresh clone with:

```sh
git config --local core.hooksPath .githooks
```

- `.githooks/commit-msg`: rejects `Co-Authored-By:` and AI-attribution trailers, enforces `^(feat|fix|docs|style|refactor|perf|test|build|ci|chore)(\([a-z0-9_/-]+\))?!?: .+$` (exempting `Merge ` and `Revert `), and requires Chinese characters (`[\u4e00-\u9fff]`) in the subject description.
- `.githooks/pre-commit`: blocks forbidden paths, `*_SUMMARY.md`, oversized files, merge conflict markers, and plaintext secrets; enforces English inline code comments on staged added/modified lines; validates staged blobs with project toolchains (`python`, `ruff`, `gofmt`, `bash -n`, `json`) and optional `.githooks/pre-commit.local` / `custom_commands`.
- `.githooks/config.json`: declarative project configuration for customizing scopes, ignored paths, file-size limits, comment rules, and custom checks.

### 5. AI Agent Guidelines
- **Never bypass**: Do not pass `--no-verify` / `-n` to `git commit`, and do not unset or redirect `core.hooksPath`.
- **Fix root causes on hook failure**: If `pre-commit` or `commit-msg` rejects a commit, fix the underlying issue (message format, forbidden path, secret, Chinese inline comment, or formatter/syntax error), re-stage the updated files, and retry `git commit`.
- **No AI attribution or report clutter**: Never add `Co-Authored-By:`, `Generated-By:`, or `AI-Assisted-By:` trailers, never stage unrelated working-tree changes, and never create or stage `*_SUMMARY.md` files.
- **Handle false-positive secrets safely**: For legitimate test fixtures or examples, prefer obvious placeholders (`example`, `sample`, `your_...`) or mark only that specific line with `githooks:allow-secret` instead of disabling `secrets.enabled`.
- **Customize via config, not managed hooks**: Put project-specific overrides in `.githooks/config.json` (preferring additive `extra_forbidden_*`, `allow_paths`, `ignore_paths`) or `.githooks/pre-commit.local` instead of editing managed hook scripts directly.
<!-- git-conventions:end -->
