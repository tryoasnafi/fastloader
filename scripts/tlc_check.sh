#!/usr/bin/env bash
# Model checks a PlusCal spec against every TLC config beside it and compares each verdict with the
# config's expectation.
#
#   scripts/tlc_check.sh spec/tla/batch/Batch.tla              # every .cfg in the folder
#   scripts/tlc_check.sh spec/tla/batch/Batch.tla AsBuilt.cfg  # one config
#
# Needs Java 11 or later and a tla2tools.jar from TLC 1.8, such as the v1.8.0 release at
# https://github.com/tlaplus/tlaplus/releases, found through the TLA2TOOLS environment variable or
# at spec/tla/tla2tools.jar. TLC 1.7 words a liveness violation differently and has no -dumpTrace.
# CI builds the tag named in .github/workflows/ci.yml.
#
# Each config starts with comment lines the checker reads:
#
#   \* expect: holds | violated          holds when the line is absent
#   \* unreachable: Label, Label         actions this config cannot run
#
# A config expected to hold is reported vacuous when an action outside its unreachable list never
# ran, because the property never faced the code that action models. The exit status is 0 when
# every config met its expectation, 1 when one did not, and 2 when the spec does not translate.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
jar=${TLA2TOOLS:-$root/spec/tla/tla2tools.jar}
if [ $# -lt 1 ]; then
	sed -n '2,/^set -euo/s/^# \{0,1\}//p' "$0"
	exit 2
fi
if [ ! -f "$jar" ]; then
	echo "tla2tools.jar not found at $jar; download it from https://github.com/tlaplus/tlaplus/releases and set TLA2TOOLS" >&2
	exit 2
fi
spec=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
shift
configs=()
if [ $# -gt 0 ]; then
	for name in "$@"; do configs+=("$(dirname "$spec")/$name"); done
else
	for cfg in "$(dirname "$spec")"/*.cfg; do configs+=("$cfg"); done
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp "$spec" "$work/"
module=$(basename "$spec")
if ! out=$(cd "$work" && java -cp "$jar" pcal.trans -nocfg "$module" 2>&1); then
	echo "$out"
	exit 2
fi

summary=()
failed=0
for cfg in "${configs[@]}"; do
	name=$(basename "$cfg" .cfg)
	expect=$(sed -nE 's/^\\\*[[:space:]]*expect:[[:space:]]*([a-z]+).*/\1/p' "$cfg")
	expect=${expect:-holds}
	unreachable=$(sed -nE 's/^\\\*[[:space:]]*unreachable:(.*)/\1/p' "$cfg" | tr ',' '\n' | sed -E 's/^[[:space:]]+//; s/[[:space:]]+$//' | grep -v '^$' | sort -u || true)
	cp "$cfg" "$work/"
	out=$(cd "$work" && java -XX:+UseParallelGC -cp "$jar" tlc2.TLC -workers auto -coverage 1 \
		-metadir "$work/states-$name" -config "$name.cfg" "$module" 2>&1 || true)

	error=$(grep -E -m1 '^Error: (Invariant [^ ]+ is violated|Temporal property [^ ]+ was violated|Deadlock reached)' <<<"$out" || true)
	if grep -q 'No error has been found' <<<"$out"; then
		verdict=holds
	elif [ -n "$error" ]; then
		verdict=violated
	else
		verdict=error
	fi
	# TLC reprints coverage during a long run, and the last report covers the whole search. Each
	# action line ends in distinct:generated, and an action that generated no state never ran.
	never_ran=$(awk '/The coverage statistics/ { last = "" ; next } { last = last $0 "\n" } END { printf "%s", last }' <<<"$out" |
		sed -nE 's/^<([A-Za-z0-9_]+) line [^>]*>: [0-9]+:0$/\1/p' | sort -u)
	missed=$(comm -23 <(echo "$never_ran") <(echo "$unreachable") | grep -v '^$' || true)
	if [ "$verdict" = holds ] && [ -n "$missed" ]; then
		verdict=vacuous
	fi

	line="$name: $verdict"
	case $verdict in
	holds) line+=" over $(grep -Eo '[0-9,]+ distinct states found' <<<"$out" | tail -1 | cut -d' ' -f1) distinct states" ;;
	vacuous) line+=", never ran: $(paste -sd, - <<<"$missed" | sed 's/,/, /g')" ;;
	violated) line+=" (${error#Error: })" ;;
	*) line+=$'\n'"$(grep -E '^Error' <<<"$out" | head -5)"$'\n'"$(tail -c 2000 <<<"$out")" ;;
	esac
	if [ "$verdict" = "$expect" ]; then
		echo "ok       $line"
	else
		echo "UNEXPECTED $line"
		failed=1
	fi
	summary+=("$name=$verdict")
done
echo "SUMMARY ${summary[*]}"
exit "$failed"
