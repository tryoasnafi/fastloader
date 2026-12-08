#!/usr/bin/env bash
# Exports behaviours of spec/tla/loader/Loader.tla for TestReplayTraces in testhook_test.go, which
# runs each one through the Go code.
#
#   scripts/loader_traces.sh            # rewrites testdata/loader-traces/
#   SIMS=50 scripts/loader_traces.sh    # random behaviours per holds config (default 20)
#
# Two kinds of behaviour, both of the design, where every boolean constant is TRUE:
#
#   - the counterexample of every witness config, the race that config shows the design reaches;
#   - random behaviours of every holds config, each run from the initial state until every process
#     is Done (TLC -simulate, stopped by the invariant Running in LoaderTraces.tla).
#
# Each trace is TLC's own JSON dump, gzipped. Needs Java and tla2tools.jar, found the way
# tlc_check.sh finds them.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
jar=${TLA2TOOLS:-$root/spec/tla/tla2tools.jar}
spec=$root/spec/tla/loader
out=$root/testdata/loader-traces
sims=${SIMS:-20}
if [ ! -f "$jar" ]; then
	echo "tla2tools.jar not found at $jar; download it from https://github.com/tlaplus/tlaplus/releases and set TLA2TOOLS" >&2
	exit 2
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp "$spec/Loader.tla" "$work/"
(cd "$work" && java -cp "$jar" pcal.trans -nocfg Loader.tla >/dev/null)
cat >"$work/LoaderTraces.tla" <<'EOF'
---- MODULE LoaderTraces ----
EXTENDS Loader
\* Violated once every process is Done, so a simulation stops there and dumps the behaviour.
Running == \E p \in DOMAIN pc : pc[p] # "Done"
====
EOF

for cfg in "$spec"/*.cfg; do
	name=$(basename "$cfg" .cfg)
	# A config that sets a constant FALSE is a backtest, not the design the Go code builds.
	grep -q '= FALSE' "$cfg" && continue
	if grep -qF '\* expect: violated' "$cfg"; then
		cp "$cfg" "$work/"
		echo "$name $name.cfg"
	else
		{ sed '/^SPECIFICATION/,$d' "$cfg"; printf 'SPECIFICATION Spec\nINVARIANT Running\n'; } >"$work/Sim$name.cfg"
		for seed in $(seq 1 "$sims"); do
			echo "$name-sim$seed Sim$name.cfg -simulate num=1 -seed $seed -depth 500"
		done
	fi
done >"$work/jobs"

export jar work
run() {
	local name=$1 cfg=$2
	shift 2
	# TLC exits nonzero whenever it finds the violation the trace is made of.
	(cd "$work" && java -XX:+UseParallelGC -cp "$jar" tlc2.TLC -workers 1 -metadir "$work/states-$name" "$@" \
		-dumpTrace json "$work/$name.json" -config "$cfg" LoaderTraces.tla >"$work/$name.log" 2>&1) || true
	if [ ! -s "$work/$name.json" ]; then
		echo "$cfg: no trace" >&2
		tail -20 "$work/$name.log" >&2
		exit 255
	fi
}
export -f run

xargs -P 8 -L 1 bash -c 'run "$@"' _ <"$work/jobs"
mkdir -p "$out"
rm -f "$out"/*.json.gz
while read -r name _; do
	gzip -n -c "$work/$name.json" >"$out/$name.json.gz"
done <"$work/jobs"
echo "wrote $(wc -l <"$work/jobs" | tr -d ' ') traces to $out"
