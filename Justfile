# List available recipes
[private]
default:
    @just --list

# Build all packages
build:
    go build ./...
    go -C internal/cmd/benchcompare build -o /dev/null ./...

# Run tests
test:
    go test ./...
    go -C internal/cmd/benchcompare test ./...

# Run tests with the race detector and coverage
test-race:
    go test -race -cover ./...
    go -C internal/cmd/benchcompare test -race -cover ./...

# Fuzz the EMF output against the AWS spec
fuzz time="1m":
    go test ./emf -run '^$' -fuzz FuzzSpecCompliance -fuzztime {{time}} -fuzzminimizetime 100x

# Run benchmarks
bench count="6":
    go test ./emf -run '^$' -bench . -benchtime 200ms -count {{count}}

# Compare benchmarks with a git ref, and fail on a regression
bench-compare ref="main" rounds="10":
    go -C internal/cmd/benchcompare tool benchcompare -base {{ref}} -rounds {{rounds}}

# Run go vet
vet:
    go vet ./...
    go -C internal/cmd/benchcompare vet ./...

# Run golangci-lint
lint:
    golangci-lint run ./...
    cd internal/cmd/benchcompare && golangci-lint run ./...

# Format code
fmt:
    go fmt ./...
    go -C internal/cmd/benchcompare fmt ./...

# Scan dependencies for known vulnerabilities
scan:
    grype dir:. --name aws-embedded-metrics-golang --fail-on medium
    go run golang.org/x/vuln/cmd/govulncheck@latest ./...
    go run golang.org/x/vuln/cmd/govulncheck@latest -C internal/cmd/benchcompare ./...

# Tidy go.mod and go.sum
tidy:
    go mod tidy
    go -C internal/cmd/benchcompare mod tidy

# Run everything CI runs
check: build vet lint test
