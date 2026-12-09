package main

import (
	"slices"
	"strconv"
)

// loaderFixes are Loader.tla's boolean CONSTANTS, each TRUE in the design. A backtest turns one off.
var loaderFixes = []string{
	"ChildByCAS", "DeadSlots", "SealsOpenBatch", "SeenMarkerOnly", "MarkerKeepsKey", "ReplacesLeaf",
	"DropsAbandoned", "LeavesEveryRef",
}

// at returns cfg with Capacity set to capacity.
func (cfg config) at(capacity int) config {
	constants := slices.Clone(cfg.constants)
	for i := range constants {
		if constants[i].name == "Capacity" {
			constants[i].value = strconv.Itoa(capacity)
		}
	}
	cfg.constants = constants
	return cfg
}

// loaderSetup runs scenario at capacity with every fix on except those named in off.
func loaderSetup(scenario string, capacity int, off ...string) []constant {
	constants := []constant{{"Scenario", strconv.Quote(scenario)}, {"Capacity", strconv.Itoa(capacity)}}
	for _, fix := range loaderFixes {
		constants = append(constants, constant{fix, tlaBool(!slices.Contains(off, fix))})
	}
	return constants
}

var loaderHolds = []string{
	"INVARIANT Safety", "INVARIANT SpareSafety", "PROPERTY CellsKeepKeys", "PROPERTY EventualAllDone",
}

func holds(name, scenario string, unreachable []string, comment string) config {
	return config{name: name, expect: "holds", unreachable: unreachable, comment: comment,
		constants: loaderSetup(scenario, 2), checks: loaderHolds}
}

// witness must break invariant, which excludes a race the design has to survive.
func witness(name, scenario, invariant, comment string) config {
	return config{name: name, expect: "violated", comment: comment,
		constants: loaderSetup(scenario, 2), checks: []string{"INVARIANT " + invariant}}
}

// backtest turns fix off, bringing back a past bug or a rejected design, and must break invariant.
func backtest(name, scenario, fix, invariant, comment string) config {
	return config{name: name, expect: "violated", comment: comment,
		constants: loaderSetup(scenario, 2, fix), checks: []string{"INVARIANT " + invariant}}
}

var loaderConfigs = []config{
	witness("AllDeadBatchSkipsFetch", "dedup", "NoAllDeadBatch",
		"Witness: a batch whose every slot is dead must execute without calling Fetch."),
	backtest("BacktestChildStoreDropsNode", "chain", "ChildByCAS", "PublishedFindable",
		"A child published by Store must drop the node another Load published, and the leaf in it."),
	backtest("BacktestInvalidateEmptiesCell", "invalidatepath", "MarkerKeepsKey", "PublishedFindable",
		"An Invalidate that empties k1's cell must cut off k2 in the node below it."),
	backtest("BacktestInvalidateOpenBatch", "invalidate", "SealsOpenBatch", "OncePerCall",
		"An Invalidate that does not seal k1's open batch must let a Load claim beside k1's old slot, so one Fetch gets k1 twice."),
	backtest("BacktestInvalidateSealOnly", "invalidate", "ReplacesLeaf", "FreshAfterInvalidate",
		"An Invalidate that only seals must leave k1's old leaf for the Load after it, which gets a value fetched before the Invalidate began."),
	backtest("BacktestLoserSlotExecutes", "dedup", "DeadSlots", "FetchedOnce",
		"A Load that loses its leaf CAS to k1 and still executes its own slot must send k1 to Fetch twice."),
	backtest("BacktestReplaceUnseenMarker", "invalidate", "SeenMarkerOnly", "OncePerCall",
		"A Load that replaces a marker swapped in after its find must publish beside k1's old slot, so one Fetch gets k1 twice."),
	holds("Chain", "chain", []string{"PrimeDrop", "DeadSlot", "Seal", "Invalidate"},
		"Three keys with equal hashes, so they chain one level below another."),
	witness("ChainGrows", "chain", "TrieStaysShallow",
		"Witness: keys with equal hashes must chain two child nodes below the root."),
	witness("ChildCASLost", "chain", "NoChildCASLost",
		"Witness: two Loads must race to CAS a child into one cell, and the loser must use the winner's node."),
	witness("DeadSlotDropped", "dedup", "NoLiveBatchWithDeadSlot",
		"Witness: a batch must execute with a dead slot left out of Fetch beside a live one."),
	witness("DeadSlotTaken", "dedup", "NoDeadSlot",
		"Witness: a Load must lose its leaf CAS to the same key and wait on the winner's slot."),
	holds("Dedup", "dedup", []string{"PrimeDrop", "Seal", "Invalidate"},
		"Two Loads of k1 and one of k2, which share root cell 0."),
	holds("Invalidate", "invalidate", []string{"ChildCAS", "PrimeDrop"},
		"Two Loads of k1 beside an Invalidate of k1, and a Load of k1 after the Invalidate returns."),
	witness("InvalidateLosesCAS", "invalidatetwice", "NoInvalidateLost",
		"Witness: an Invalidate must lose its CAS to another Invalidate of the same leaf."),
	holds("InvalidatePath", "invalidatepath", []string{"PrimeDrop"},
		"Loads of k1 and k2, which share root cell 0, an Invalidate of k1, and a Load of k2 after it returns."),
	witness("InvalidateRefetches", "invalidate", "NeverRefetched",
		"Witness: an Invalidate must make k1 reach Fetch a second time."),
	witness("InvalidateSealsBatch", "invalidate", "NoInvalidateSeals",
		"Witness: an Invalidate must seal k1's batch while it is still open."),
	holds("InvalidateTwice", "invalidatetwice", []string{"ChildCAS", "PrimeDrop"},
		"A Load of k1 beside two Invalidates of k1, and a Load of k1 after the second returns."),
	holds("LoadAll", "loadall", []string{"PrimeDrop", "Seal", "Invalidate"},
		"LoadAll of k1, k2, k1 beside a Load of k2."),
	witness("LoadAllSpansBatches", "loadall", "LoadAllStaysInOneBatch",
		"Witness: LoadAll's keys must land in more than one batch."),
	holds("Overwrite", "overwrite", []string{"ChildCAS"},
		"A Load, an Invalidate and a Prime of k1, and a Load of k1 after the Invalidate and the Prime return."),
	holds("Prime", "prime", []string{"ChildCAS", "Seal", "Invalidate"},
		"A Prime of k1 racing two Loads of k1."),
	witness("PrimeFillsMarker", "overwrite", "NoPrimeFillsMarker",
		"Witness: a Prime must swap its leaf in for an Invalidate's marker."),
	witness("PrimeHit", "prime", "NoPrimeHit",
		"Witness: a Load must hit the leaf Prime published."),
	witness("PrimeRestarts", "overwrite", "NoPrimeRestart",
		"Witness: a Prime must meet a marker newer than its find saw and start over."),
	witness("UnseenMarkerRestart", "invalidate", "NoLoadRestart",
		"Witness: a Load must meet a marker newer than its find saw, mark its slot dead and start over."),
	witness("WaiterOutlivesLeaf", "invalidate", "WaitersGetLatestLeaf",
		"Witness: a Load must get the result of a leaf an Invalidate swapped out while it waited."),
	witness("WalkPastMarker", "invalidatepath", "NoWalkPastMarker",
		"Witness: a walk for k2 must pass k1's marker to reach the node below it."),

	holds("Abandon", "abandon", []string{"ChildCAS", "PrimeDrop"},
		"Two Loads of k1, one whose ctx can end, while their Fetch calls take time."),
	holds("AbandonLoadAll", "abandonloadall", []string{"PrimeDrop"},
		"A LoadAll of k1 and k2 whose ctx can end, at Capacity 1 so its keys wait on two batches, beside a Load of k2.").at(1),
	holds("AbandonPrime", "abandonprime", []string{"ChildCAS", "DeadSlot"},
		"A Load of k1 whose ctx can end, a Prime of k1 after it returns, and a Load of k1 after the Prime returns."),
	holds("AbandonInvalidate", "abandoninvalidate", []string{"ChildCAS", "PrimeDrop"},
		"A Load of k1 whose ctx can end, a Load of k1, and an Invalidate of k1, while their Fetch calls take time."),
	witness("Abandons", "abandon", "NoAbandon",
		"Witness: every caller waiting on a batch must leave, so the last leave abandons it."),
	witness("CancelsRunningFetch", "abandon", "NoCancelledFetch",
		"Witness: the last caller must leave while the batch's Fetch runs, and cancel it."),
	witness("SkipsUnwaitedFetch", "abandon", "NoSkippedFetch",
		"Witness: a batch must be abandoned before execute starts, which then skips Fetch."),
	witness("JoinMeetsAbandoned", "abandon", "NoJoinOnAbandoned",
		"Witness: a Load must find a leaf whose batch was abandoned, drop it and start over."),
	witness("OthersKeepFetch", "abandon", "NoLeaveBesideOthers",
		"Witness: a caller must leave a batch another caller still waits on, which keeps the batch."),
	witness("RefetchesAbandoned", "abandon", "NeverRefetched",
		"Witness: an abandoned batch must send its key to Fetch a second time, with no Invalidate."),
	witness("LoadAllLeavesEach", "abandonloadall", "LeavesOneBatch",
		"Witness: a LoadAll whose ctx ended must leave both batches its keys wait on.").at(1),
	witness("PrimeReplacesAbandoned", "abandonprime", "NoPrimeOverAbandoned",
		"Witness: a Prime must find k1's abandoned leaf and store its value in place of it."),
	witness("DropLosesToInvalidate", "abandoninvalidate", "NoDropLost",
		"Witness: a Load dropping an abandoned leaf must lose its CAS to an Invalidate of the same leaf."),
	backtest("BacktestCachesAbandoned", "abandon", "DropsAbandoned", "ResultIsOwnKey",
		"A Load that keeps an abandoned batch's result must get the error of a Fetch the other callers gave up on."),
	backtest("BacktestLoadAllSkipsLeaves", "abandonloadall", "LeavesEveryRef", "UnwaitedIsAbandoned",
		"A LoadAll that returns at its first left batch must leave its other batch counted, so its Fetch runs for nobody.").at(1),
}
