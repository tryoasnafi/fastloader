#!/usr/bin/env bash
# Runs the jobs of .github/workflows/ci.yml on this machine, in the same order and with the same
# commands, and stops at the first failure.
#
#   scripts/ci.sh                # every job
#   scripts/ci.sh go tla         # only the named jobs: go, examples, benchmarks, tla, lean
#
# go needs golangci-lint (CI pins v2.6.2), tla needs Java and a tla2tools.jar found the way
# tlc_check.sh finds it, and lean needs elan. The tla job rewrites testdata/loader-traces/, so a
# spec change without fresh traces shows up in git status afterwards.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

job_go() {
	go vet ./...
	go vet -tags fastloader_testhook ./...
	go test -race ./...
	go test -race -tags fastloader_testhook ./...
	go test -run '^$' -bench . -benchtime 1x ./...
	golangci-lint run ./...
	golangci-lint run --build-tags fastloader_testhook ./...
}

job_examples() {
	(cd examples && go vet ./... && go test -race ./...)
}

job_benchmarks() {
	(cd benchmarks && go vet ./... && go test -run '^$' -bench . -benchtime 1x ./...)
}

job_tla() {
	# CI runs git diff on a clean checkout; here other edits may be unstaged, so compare the configs
	# before and after the generator instead.
	local before
	before=$(configs_digest)
	go run ./scripts/tlaconfigs
	if [ "$(configs_digest)" != "$before" ]; then
		echo "spec/tla configs differed from scripts/tlaconfigs, which rewrote them; review git diff spec/tla" >&2
		exit 1
	fi
	scripts/tlc_check.sh spec/tla/batch/Batch.tla
	scripts/tlc_check.sh spec/tla/loader/Loader.tla
	scripts/loader_traces.sh
	FASTLOADER_REQUIRE_TRACES=1 go test -tags fastloader_testhook -run TestReplayTraces .
}

configs_digest() {
	(cd spec/tla && ls ./*/*.cfg && cat ./*/*.cfg) | shasum
}

job_lean() {
	(cd spec/lean && lake build)
}

jobs=("$@")
if [ ${#jobs[@]} -eq 0 ]; then
	jobs=(go examples benchmarks tla lean)
fi
for job in "${jobs[@]}"; do
	if ! declare -F "job_$job" >/dev/null; then
		echo "unknown job $job; want go, examples, benchmarks, tla or lean" >&2
		exit 2
	fi
done
for job in "${jobs[@]}"; do
	echo "== $job"
	"job_$job"
done
echo "== all passed: ${jobs[*]}"
