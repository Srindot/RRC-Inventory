# RRC Inventory

Lab management site for the Robotics Research Centre: Go (gin, gorm,
Postgres) in `backend/`, SvelteKit static site (Tabler UI, Rosé Pine theme)
in `frontend/`.

- **Read [docs/STYLE.md](docs/STYLE.md) before adding or changing pages.** It
  has the wording rules (Title Case for names, sentence case for actions),
  the shared components (`lib/nav.js`, `PageHeader`, `EmptyState`, `Modal`,
  `StatusBadge`, `toast`, `QrScanner`) and the "How to add a feature"
  checklist. [docs/DESIGN.md](docs/DESIGN.md) covers the look;
  [docs/RUNBOOK.md](docs/RUNBOOK.md) the server.
- Every page is registered in `frontend/src/lib/nav.js`; the menu, home
  tiles, search and page headers come from it.
- Item changes are logged with `logItemEvent` (`backend/catalogue_models.go`).
- Don't deploy, push, run `./restart.sh` or touch the running containers
  unless asked.

## Build and test

Go and Node are not installed on the host; use Docker.

Backend (format, vet, tests). The database tests need a scratch Postgres;
without `TEST_DATABASE_URL` they are skipped:

```bash
docker network create rrc-test
docker run -d --rm --name rrc-test-pg --network rrc-test -e POSTGRES_PASSWORD=test -e POSTGRES_DB=test postgres:16-alpine
cd backend && docker run --rm --network rrc-test -u $(id -u):$(id -g) -e HOME=/tmp -e GOCACHE=/tmp/gocache \
  -e TEST_DATABASE_URL='postgresql://postgres:test@rrc-test-pg:5432/test?sslmode=disable' \
  -v "$PWD":/src -v rrc-gomod:/go/pkg/mod -w /src golang:1.24 sh -c 'gofmt -l .; go vet ./... && go test ./...'
docker rm -f rrc-test-pg && docker network rm rrc-test
```

Frontend build:

```bash
cd frontend && docker run --rm -v "$PWD":/src:ro -v rrc-npm:/root/.npm node:20.19.5-alpine3.22 \
  sh -c 'cp -r /src /app && cd /app && rm -rf node_modules && npm install --no-audit --no-fund >/dev/null 2>&1 && npm run build 2>&1 | tail -15'
```

Adding an npm package: run `npm install --save-exact <pkg>@<version>` in the
same image with `frontend/` mounted read-write, then `chown` the results back
to your user. `package-lock.json` is gitignored.

Both must pass before committing. `TestNoRawPathParamsInQueries` fails if a
query takes `c.Param(...)` as a bare condition.
