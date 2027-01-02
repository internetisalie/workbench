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
override fail = { echo "$@: $(1)" >&2; exit 1; }
override setup := review mise.toml and run mise trust then mise install --locked
override go_setup := for cgo install a C compiler and toolchain on PATH or correct CC; set CGO_ENABLED=1 for race tests; for pinned tools $(setup)

.PHONY: check check-public tools glimmer discover fmt fmt-check vet lint build deps clean-unit clean-integration
.PHONY: test test-unit test-integration test-unit-report test-integration-report

ifneq ($(filter check-public,$(MAKECMDGOALS)),)
ifneq ($(MAKECMDGOALS),check-public)
$(error Run make check-public separately from full targets)
endif
override GLIMMER_PKGS := ./cmd/demo ./cmd/notes-server ./demo/app/notebooks ./demo/app/storage ./demo/notes/supply
override PKGS = $(filter-out $(GLIMMER_PKGS),$(patsubst $(MODULE)%,.%,$(ALL)))
override UNIT_REQUIRED :=
override REPORTS := $(CURDIR)/reports/public
override RETRIES := --rerun-fails --rerun-fails-max-failures 3 --rerun-fails-abort-on-data-race --rerun-fails-report "$(REPORTS)/unit.reruns"
check-public: clean-unit discover

# Discover once after cleanup. -find lists packages without loading imports.
discover: tools
	$(eval override ALL := $$(shell GOWORK=$(GOWORK) GOTOOLCHAIN=$(GOTOOLCHAIN) GOFLAGS=$(GOFLAGS) $(TOOL) go list -find ./...))
	$(if $(filter-out 0,$(.SHELLSTATUS)),$(error Public package discovery failed; check go.mod and $(setup)))
else
override PKGS := ./...
override UNIT_REQUIRED := $(MODULE)/cmd/demo/TestPicture $(MODULE)/demo/notes/supply/TestBehavior
override REPORTS := $(CURDIR)/reports
override RETRIES :=
override export DEMO_PICTURE := $(REPORTS)/demo.png
endif

check test: clean-unit clean-integration
test-unit-report: clean-unit
test-integration-report: clean-integration
ifneq ($(MAKECMDGOALS),check-public)
check vet build deps test-unit-report test-integration-report: glimmer
endif
check check-public: fmt-check lint build deps test-unit-report
check: test-integration-report

clean-unit:
	@rm -f -- "$(REPORTS)/unit.json" "$(REPORTS)/unit.ctrf.json" "$(REPORTS)/unit.reruns" "$(REPORTS)/demo.png" || \
		$(call fail,unit results may be stale; check rm on PATH and write access to $(REPORTS) then rerun)

clean-integration:
	@rm -f -- "$(REPORTS)/integration.json" "$(REPORTS)/integration.ctrf.json" || \
		$(call fail,integration results may be stale; check rm on PATH and write access to $(REPORTS) then rerun)

tools:
	@command -v mise >/dev/null || $(call fail,install mise on PATH and run mise install --locked)

glimmer fmt fmt-check: tools
glimmer:
	@command -v git >/dev/null || $(call fail,install Git on PATH to verify ../glimmer)
	@tag=$$(git -C ../glimmer describe --tags --exact-match) || $(call fail,check out ../glimmer at the release in go.mod including its Git tag); \
	dirty=$$(git -C ../glimmer status --porcelain) || $(call fail,restore Git access to ../glimmer); \
	root=$$($(TOOL) go list -m -f '{{.Version}} {{.Dir}}' code.internetisalie.net/glimmer) || $(call fail,check root go.mod and $(setup)); \
	notes=$$($(NOTES) go list -m -f '{{.Version}} {{.Dir}}' code.internetisalie.net/glimmer) || $(call fail,check $(INTEGRATION)/go.mod and $(setup)); \
	lib=$$($(NOTES) go list -m -f '{{.Dir}}' $(MODULE)) || $(call fail,restore the Workbench requirement in $(INTEGRATION)/go.mod); \
	test -z "$$dirty" && test "$$root" = "$$tag $(abspath ../glimmer)" && \
	test "$$notes" = "$$root" && test "$$lib" = "$(CURDIR)" || \
		$(call fail,restore a clean pinned ../glimmer and check both go.mod replacements: tag $$tag; root $$root; integration $$notes; Workbench $$lib)

fmt:
	$(TOOL) golangci-lint fmt $(LINT_CONFIG) || $(call fail,check write access and .golangci.yml; $(setup))

fmt-check:
	$(TOOL) golangci-lint fmt $(LINT_CONFIG) --diff || $(call fail,run make fmt for diffs; for setup errors check .golangci.yml and $(setup))

vet:
	$(TOOL) go vet $(PKGS) || $(call fail,fix the reported Go errors; $(go_setup))
ifneq ($(MAKECMDGOALS),check-public)
	$(NOTES) go vet -tags=integration ./... || $(call fail,fix the tagged integration errors and check module access; $(go_setup))
endif

lint: vet
	$(TOOL) golangci-lint run $(LINT_CONFIG) $(PKGS) || $(call fail,fix the reported findings; $(go_setup))
ifneq ($(MAKECMDGOALS),check-public)
	$(NOTES) golangci-lint run $(LINT_CONFIG) --build-tags=integration ./... || $(call fail,fix the tagged integration findings; $(go_setup))
endif

build:
	CGO_ENABLED=0 $(TOOL) go build $(PKGS) || $(call fail,fix the CGO-disabled build errors; for pinned tools $(setup))

deps:
	$(TOOL) govulncheck -test $(PKGS) || $(call fail,check database access and update affected dependencies; $(go_setup))
ifneq ($(MAKECMDGOALS),check-public)
	$(NOTES) govulncheck -test -tags=integration ./... || $(call fail,check database access and update affected integration dependencies; $(go_setup))
	$(TOOL) go mod verify || $(call fail,restore verified root dependencies and rerun make deps)
	$(NOTES) go mod verify || $(call fail,restore verified integration dependencies and rerun make deps)
endif

test: test-unit test-integration
test-unit: test-unit-report
test-integration: test-integration-report

# gotestsum owns the verdict. CTRF exits 1 even for a failure recovered on retry.
define report
	mkdir -p "$(REPORTS)" || $(call fail,check mkdir on PATH and make $(REPORTS) writable)
	status=0; $(2) gotestsum --format testname --jsonfile "$(REPORTS)/$(1).json" $(3) || { \
		status=$$?; echo "$@: fix the reported $(1) test errors; $(go_setup)" >&2; }; \
	ctrf="$(REPORTS)/$(1).ctrf.json"; conversion=0; \
	$(TOOL) go-ctrf-json-reporter -quiet -output "$$ctrf" < "$(REPORTS)/$(1).json" || conversion=$$?; \
	command -v jq >/dev/null || $(call fail,install jq on PATH to check $(1) results); \
	if test "$$conversion" -ne 0; then \
		test "$$conversion" -eq 1 && jq -e --argjson status "$$status" \
			'.results.summary | . and ($$status != 0 or (.failed == 0 and .flaky > 0))' "$$ctrf" >/dev/null || \
			$(call fail,CTRF conversion failed; check $(REPORTS)/$(1).json and output permissions; $(setup)); \
	fi; \
	exit $$status
endef

define check-results
	@problem=$$(jq -ers 'def name: .Package + "/" + .Test; \
		if any(.[]; (.Action | type) != "string" or (.Package | type) != "string" or \
			(.Test != null and (.Test | type) != "string")) then error("invalid Go test events") else . end | \
		[.[] | select(.Test and .Action == "skip") | name] as $$skipped | \
		($$ARGS.positional - [.[] | select(.Test and .Action == "pass") | name]) as $$missing | \
		if $$skipped != [] then "skipped tests: \($$skipped | join(" ")) — remove skips and rerun" \
		elif $$missing != [] then "missing passes: \($$missing | join(" ")) — restore the tests and rerun without filters" \
		else "" end' --args $(2) < "$(REPORTS)/$(1).json") || \
		$(call fail,jq could not read valid events; check jq and permissions and regenerate $(REPORTS)/$(1).json); \
	test -z "$$problem" || $(call fail,$$problem)
endef

test-unit-report:
	$(call report,unit,$(TOOL),--packages "$(PKGS)" $(RETRIES) -- -race -count=1 -timeout=2m)
	$(call check-results,unit,$(UNIT_REQUIRED))

test-integration-report:
	@echo "TestServerInContainer requires Docker access and alpine:3.22."
	$(call report,integration,$(NOTES),-- -tags=integration -count=1 -timeout=2m ./...)
	$(call check-results,integration,$(MODULE)/$(INTEGRATION)/TestServerInContainer)
