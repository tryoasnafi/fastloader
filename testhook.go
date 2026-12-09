package fastloader

// The test hooks let a test built with the fastloader_testhook tag stop a goroutine at a site and
// replace the hash, the spare's spin limit and the batch timer (testhook_on.go). In a normal build
// testhook_off.go makes hookAt empty and the other hooks return their defaults, and every call
// inlines away. They live in this package because Go inlines a call inside generic code into a
// user's instantiation only when the callee belongs to the generic code's own package.
//
// Every site except siteHoldingSpare, siteLeafEmpty, siteMarkerSeen, siteChunkCAS, siteRunningBit
// and siteCloseDone starts one step of spec/tla/loader/Loader.tla and is named after that step's
// label, so a test can replay a TLC trace through the Go code one step at a time. execute reports
// siteStart and siteFinish with its batch through hookExecute, since each batch runs on a
// goroutine of its own; they start the steps of the spec's timer process.

// hookSite is a point in the Load, Prime and Invalidate paths where a test can stop a goroutine.
type hookSite uint8

const (
	siteFind         hookSite = iota // find, before each cell's loads: Find
	siteClaim                        // claim, before each look at req.cur: Claim
	siteRollover                     // claim, before req.spare.Swap: Rollover
	siteHoldingSpare                 // claim, holding next, the spare or a fresh batch, before its CAS
	siteLeafCAS                      // insert, before each cell's leaf CAS: LeafCAS
	siteLeafEmpty                    // insert, after the leaf load saw the cell empty, before the CAS
	siteMarkerSeen                   // insert, after the leaf load saw find's marker, before the CAS
	siteChildCAS                     // insert, before the CAS of a fresh child node: ChildCAS
	siteChunkCAS                     // slotLeaf, before the CAS of a fresh chunk of batch slots
	siteDeadSlot                     // resolve, after the leaf CAS lost to the same key: DeadSlot
	siteCommit                       // commit: Commit
	siteWaitAll                      // wait, once per waited slot: WaitAll
	sitePrimeDrop                    // prime, before returning without publishing: PrimeDrop
	siteSeal                         // swapInMarker, before it seals the leaf's open batch: Seal
	siteInvalidate                   // swapInMarker, before the CAS that swaps in the marker: Invalidate
	siteJoin                         // join, before it counts the caller: Join
	siteStart                        // execute, before it checks the batch is wanted: TimerLoop
	siteFinish                       // execute, after Fetch returned: TimerLoop
	siteRunningBit                   // execute, after its abandoned check, before it sets runningBit
	siteCloseDone                    // execute, after it set finishedBit, before it closes done
	siteCount
)
