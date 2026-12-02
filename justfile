# Flimsi tasks. `just` lists them.
set dotenv-load := false

default:
    @just --list

# Run locally on :8080 with SQLite in ./data (plain HTTP).
run:
    FLIMSI_DATABASE_URL=sqlite://./data/flimsi.db FLIMSI_INSECURE_COOKIES=true FLIMSI_MCP_ENABLED=true FLIMSI_LOG_FORMAT=text go run ./cmd/flimsi

# Build the binary into ./bin/flimsi.
build:
    CGO_ENABLED=0 go build -trimpath -o bin/flimsi ./cmd/flimsi

# Run all unit and integration tests with race detector.
test:
    go test -race ./...

# Format check and go vet.
lint:
    test -z "$(gofmt -l .)"
    go vet ./...

# Lint and template the Helm chart.
helm:
    helm lint deploy/helm/flimsi --strict
    helm template flimsi deploy/helm/flimsi > /dev/null

# Build the container image locally.
image tag="flimsi:dev":
    docker build -t {{tag}} --build-arg COMMIT=$(git rev-parse HEAD) .

# Snapshot the local SQLite database.
backup:
    FLIMSI_DATABASE_URL=sqlite://./data/flimsi.db go run ./cmd/flimsi backup

# Build the website (landing page plus docs/) into site/_site and check its links.
site:
    cd site && npm ci && node build.mjs && node check-links.mjs
