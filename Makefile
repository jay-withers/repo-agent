SHELL := /bin/bash
.SHELLFLAGS := -o pipefail -c
TF_DIR := terraform
ENV ?= dev

AWS_REGION ?= eu-west-2
export AWS_REGION
# Must match Terraform's local.name.
FUNCTION = repoagent-$(ENV)

IMAGE_TAG ?= $(shell git rev-parse --short HEAD)
# `file` means the ?= default fired rather than the caller passing one.
IMAGE_TAG_EXPLICIT := $(filter-out file,$(origin IMAGE_TAG))
RELEASE_ZIP = https://github.com/jay-withers/repo-agent/releases/download/$(IMAGE_TAG)/repoagent.zip

.DEFAULT_GOAL := help

.PHONY: help install lint test typecheck run url build deploy deployed-tag smoke start logs state restore init fmt validate plan apply secrets

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) \
		| awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}'

install: ## Install mise tools (Go, golangci-lint, the Terraform tools) and pre-commit hooks
	mise install
	pre-commit install
	pre-commit install --hook-type commit-msg
	go mod download

test: ## Run gofmt, go vet, golangci-lint and the suite (go test -race)
	@unformatted="$$(gofmt -l cmd internal)"; \
		if [ -n "$$unformatted" ]; then echo "gofmt needed:"; echo "$$unformatted"; exit 1; fi
	go vet ./...
	golangci-lint run ./...
	go test -race ./...

typecheck: ## go vet: the compiler's checks beyond type-checking
	go vet ./...

lint: ## Run every pre-commit hook against every file
	pre-commit run --all-files

# Needs GITHUB_APP_ID and GITHUB_APP_PRIVATE_KEY in the environment or .env; no AWS.
run: ## Scan and print the digest locally, sending no email
	go run ./cmd/repoagent render

url: ## Print the app's URL (it has none: it's a scheduled function)
	@echo "repo-agent has no URL: it runs as a Lambda function on a weekly schedule. make logs shows its last run."

build: ## Build dist/repoagent.zip for Lambda (set IMAGE_TAG, defaults to the git SHA)
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -tags lambda.norpc \
		-ldflags="-s -w -X main.version=$(IMAGE_TAG)" -o dist/bootstrap ./cmd/repoagent
	cd dist && python3 -m zipfile -c repoagent.zip bootstrap

# The release's own zip, so a rollback deploys what ran before, not a rebuild.
deploy: ## Roll a release onto the function (IMAGE_TAG required)
	@if [ -z "$(IMAGE_TAG_EXPLICIT)" ]; then \
		echo "error: pass a release explicitly, e.g. make deploy IMAGE_TAG=v0.1.0" >&2; exit 1; fi
	@mkdir -p dist
	curl -fsSL --retry 3 -o dist/release.zip "$(RELEASE_ZIP)"
	aws lambda update-function-code --function-name $(FUNCTION) --zip-file fileb://dist/release.zip --query CodeSha256 --output text
	aws lambda wait function-updated-v2 --function-name $(FUNCTION)
	aws lambda publish-version --function-name $(FUNCTION) --description "$(IMAGE_TAG)" --query Version --output text

# Empty until the first deploy: only a deploy publishes a version.
deployed-tag: ## Print the release live on the function
	@aws lambda list-versions-by-function --function-name $(FUNCTION) --output json \
		| jq -r '.Versions as $$v | $$v[] | select(.Version == "$$LATEST").CodeSha256 as $$live | [$$v[] | select(.Version != "$$LATEST" and .CodeSha256 == $$live).Description] | last // ""'

# selfcheck neither scans nor emails.
smoke: ## Check IMAGE_TAG is live on the function, and selfcheck it (IMAGE_TAG required)
	@if [ -z "$(IMAGE_TAG_EXPLICIT)" ]; then \
		echo "error: pass the release to check, e.g. make smoke IMAGE_TAG=v0.1.0" >&2; exit 1; fi
	@live="$$($(MAKE) -s --no-print-directory deployed-tag)"; \
		[ "$$live" = "$(IMAGE_TAG)" ] || { echo "smoke: $(FUNCTION) runs '$$live', not $(IMAGE_TAG)" >&2; exit 1; }
	@mkdir -p dist
	@aws lambda invoke --function-name $(FUNCTION) --cli-read-timeout 900 --log-type Tail \
		--cli-binary-format raw-in-base64-out --payload '{"command":"selfcheck"}' \
		--output json dist/selfcheck.json > dist/invoke.json
	@jq -r '.LogResult | @base64d' dist/invoke.json
	@jq -e '.FunctionError == null' dist/invoke.json > /dev/null \
		|| { echo "smoke: selfcheck failed: $$(cat dist/selfcheck.json)" >&2; exit 1; }
	@echo "smoke: $(FUNCTION) runs $(IMAGE_TAG) and its selfcheck passed"

start: ## Run one scan now, which emails the digest
	aws lambda invoke --function-name $(FUNCTION) --invocation-type Event \
		--cli-binary-format raw-in-base64-out --payload '{"command":"scan"}' /dev/null

logs: ## Show the last day of the function's logs, and follow them
	aws logs tail /aws/lambda/$(FUNCTION) --since 1d --follow

state: ## Print what the scan remembers between runs
	@STATE_TABLE=$(FUNCTION)-state go run ./cmd/repoagent state

restore: ## Load a saved state document into an empty table (STATE_FILE required)
	@[ -n "$(STATE_FILE)" ] || { echo "error: pass the saved document, e.g. make restore STATE_FILE=state.json" >&2; exit 1; }
	STATE_TABLE=$(FUNCTION)-state go run ./cmd/repoagent restore < "$(STATE_FILE)"

secrets: ## Prompt for each secret and save it to Parameter Store
	@bash scripts/set-secrets.sh /$(FUNCTION)

init: ## terraform init, without configuring the state backend
	terraform -chdir=$(TF_DIR) init -backend=false

fmt: ## terraform fmt -recursive
	terraform -chdir=$(TF_DIR) fmt -recursive

validate: init ## terraform init + validate (no AWS credentials needed)
	terraform -chdir=$(TF_DIR) validate

plan: ## terraform init + plan
	terraform -chdir=$(TF_DIR) init -reconfigure -backend-config=backends/$(ENV).hcl
	terraform -chdir=$(TF_DIR) plan -var-file=environments/$(ENV).tfvars

apply: ## terraform init + apply
	terraform -chdir=$(TF_DIR) init -reconfigure -backend-config=backends/$(ENV).hcl
	terraform -chdir=$(TF_DIR) apply -var-file=environments/$(ENV).tfvars
