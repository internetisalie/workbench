.DEFAULT_GOAL := check
.NOTPARALLEL:
.SHELLFLAGS := -ec

override export GOWORK := off
override export GOTOOLCHAIN := local
override export GOFLAGS := -mod=readonly
override TOOL := mise exec --
override LINT_CONFIG := --config="$(CURDIR)/.golangci.yml"
override MODULE := github.com/internetisalie/workbench
override INTEGRATION := demo/notes/integration
override NOTES := mise -C $(INTEGRATION) exec --

.PHONY: check check-public glimmer fmt fmt-check vet lint build deps clean-unit clean-integration
.PHONY: test test-unit test-integration test-unit-report test-integration-report

ifneq ($(filter check-public,$(MAKECMDGOALS)),)
ifneq ($(MAKECMDGOALS),check-public)
$(error Run make check-public separately from full targets)
endif
# -find lists packages without loading their imports.
override ALL := $(shell $(TOOL) go list -find ./...)
ifneq ($(.SHELLSTATUS),0)
$(error Cannot list Workbench packages; run mise install --locked and check go.mod)
endif
override PKGS := $(filter-out ./cmd/demo ./cmd/notes-server ./demo/notes/supply,$(patsubst $(MODULE)%,.%,$(ALL)))
override REPORTS := $(CURDIR)/reports/public
override RETRIES := --rerun-fails --rerun-fails-max-failures 3 --rerun-fails-abort-on-data-race --rerun-fails-report "$(REPORTS)/unit.reruns"
else
override PKGS := ./...
override REPORTS := $(CURDIR)/reports
override RETRIES :=
override export DEMO_PICTURE := $(REPORTS)/demo.png
endif

check test: clean-unit clean-integration
check-public: clean-unit
test-unit-report: clean-unit
test-integration-report: clean-integration
ifneq ($(MAKECMDGOALS),check-public)
check vet lint build deps test-unit-report test-integration-report: glimmer
endif
check check-public: fmt-check vet lint build deps test-unit-report
check: test-integration-report

clean-unit:
	@rm -f -- "$(REPORTS)/unit.json" "$(REPORTS)/unit.ctrf.json" "$(REPORTS)/unit.reruns" "$(REPORTS)/demo.png"

clean-integration:
	@rm -f -- "$(REPORTS)/integration.json" "$(REPORTS)/integration.ctrf.json"

glimmer:
	@echo "Full checks require a clean ../glimmer at the release in go.mod (including its Git tag)."
	@tag=$$(git -C ../glimmer describe --tags --exact-match); \
	dirty=$$(git -C ../glimmer status --porcelain); \
	root=$$($(TOOL) go list -m -f '{{.Version}} {{.Dir}}' code.internetisalie.net/glimmer); \
	notes=$$($(NOTES) go list -m -f '{{.Version}} {{.Dir}}' code.internetisalie.net/glimmer); \
	lib=$$($(NOTES) go list -m -f '{{.Dir}}' $(MODULE)); \
	test -z "$$dirty" && test "$$root" = "$$tag $(abspath ../glimmer)" && \
	test "$$notes" = "$$root" && test "$$lib" = "$(CURDIR)" || { \
		echo "Check both go.mod files and restore the pinned sibling: found $$tag, root $$root, integration $$notes, Workbench $$lib" >&2; exit 1; }

fmt:
	$(TOOL) golangci-lint fmt $(LINT_CONFIG)

fmt-check:
	$(TOOL) golangci-lint fmt $(LINT_CONFIG) --diff

vet:
	$(TOOL) go vet $(PKGS)
ifneq ($(MAKECMDGOALS),check-public)
	$(NOTES) go vet -tags=integration ./...
endif

lint:
	$(TOOL) golangci-lint run $(LINT_CONFIG) $(PKGS)
ifneq ($(MAKECMDGOALS),check-public)
	$(NOTES) golangci-lint run $(LINT_CONFIG) --build-tags=integration ./...
endif

build:
	CGO_ENABLED=0 $(TOOL) go build $(PKGS)

deps:
	$(TOOL) govulncheck -test $(PKGS)
ifneq ($(MAKECMDGOALS),check-public)
	$(NOTES) govulncheck -test -tags=integration ./...
	$(TOOL) go mod verify
	$(NOTES) go mod verify
endif

test: test-unit test-integration
test-unit: test-unit-report
test-integration: test-integration-report

define report
	mkdir -p "$(REPORTS)"
	status=0; $(2) gotestsum --format testname --jsonfile "$(REPORTS)/$(1).json" $(3) || status=$$?; \
	$(TOOL) go-ctrf-json-reporter -quiet -output "$(REPORTS)/$(1).ctrf.json" < "$(REPORTS)/$(1).json"; \
	exit $$status
endef

define require-pass
	@jq -es 'any(.[]; .Package == "$(MODULE)/$(2)" and .Test == "$(3)" and .Action == "pass") and all(.[]; .Test == null or .Action != "skip")' \
		"$(REPORTS)/$(1).json" || { echo "Restore $(3) and run make test-$(1) without filters or skips" >&2; exit 1; }
endef

test-unit-report:
	$(call report,unit,$(TOOL),--packages "$(PKGS)" $(RETRIES) -- -race -count=1 -timeout=2m)
ifneq ($(MAKECMDGOALS),check-public)
	$(call require-pass,unit,cmd/demo,TestPicture)
	$(call require-pass,unit,demo/notes/supply,TestBehavior)
endif

test-integration-report:
	@echo "TestServerInContainer requires Docker access and alpine:3.22."
	$(call report,integration,$(NOTES),-- -tags=integration -count=1 -timeout=2m ./...)
	$(call require-pass,integration,$(INTEGRATION),TestServerInContainer)
