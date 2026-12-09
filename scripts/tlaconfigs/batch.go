package main

import "strconv"

// batchSetup holds Batch.tla's CONSTANTS.
type batchSetup struct {
	Callers             []string
	Capacity            int
	UseTimer            bool
	DispatchOnSealOnly  bool
	CommitIgnoresSealed bool
	SpareRollover       bool
	SpinLimit           int
	SpareByLoad         bool
}

// batchDesign is the word protocol batch.go runs, changed by each change in order.
func batchDesign(changes ...func(*batchSetup)) []constant {
	s := batchSetup{
		Callers: []string{"c1", "c2", "c3"}, Capacity: 2, UseTimer: true, SpareRollover: true, SpinLimit: 1,
	}
	for _, change := range changes {
		change(&s)
	}
	return []constant{
		{"Callers", tlaSet(s.Callers)},
		{"Capacity", strconv.Itoa(s.Capacity)},
		{"UseTimer", tlaBool(s.UseTimer)},
		{"DispatchOnSealOnly", tlaBool(s.DispatchOnSealOnly)},
		{"CommitIgnoresSealed", tlaBool(s.CommitIgnoresSealed)},
		{"SpareRollover", tlaBool(s.SpareRollover)},
		{"SpinLimit", strconv.Itoa(s.SpinLimit)},
		{"SpareByLoad", tlaBool(s.SpareByLoad)},
	}
}

func twoCallers(s *batchSetup) { s.Callers = []string{"c1", "c2"} }
func noSpare(s *batchSetup)    { s.SpareRollover = false }

var batchHolds = []string{"INVARIANT Safety", "PROPERTY EventualAllDone"}

var batchConfigs = []config{
	{name: "AsBuilt", expect: "holds", constants: batchDesign(), checks: batchHolds,
		comment: "The design: three claimers, Capacity 2, timer on, spare rollover with one spin."},
	{name: "Wider", expect: "holds", checks: batchHolds,
		constants: batchDesign(noSpare, func(s *batchSetup) {
			s.Callers, s.Capacity = []string{"c1", "c2", "c3", "c4"}, 3
		}),
		unreachable: []string{"Install", "Refill"},
		comment: "Four claimers into Capacity 3 batches. The word protocol does not depend on the spare; with it, " +
			"four claimers did not finish in 9 minutes and 4.6 GB, so AsBuilt covers the spare with three."},
	{name: "CapacityOne", expect: "holds", checks: batchHolds,
		constants:   batchDesign(twoCallers, func(s *batchSetup) { s.Capacity = 1 }),
		unreachable: []string{"Arm"},
		comment:     "Capacity 1: every successor is sealed when it is published and no timer is armed."},
	{name: "NoSpin", expect: "holds", checks: batchHolds,
		constants: batchDesign(func(s *batchSetup) { s.SpinLimit = 0 }),
		comment:   "SpinLimit 0: a claimer that finds no spare allocates at once."},
	{name: "RolloverWithoutSpare", expect: "holds", checks: batchHolds,
		constants: batchDesign(noSpare), unreachable: []string{"Install", "Refill"},
		comment: "Without the spare: every rollover racer allocates its own successor."},
	{name: "TimerSealsWithPendingCommit", expect: "violated", constants: batchDesign(),
		checks:  []string{"INVARIANT TimerNeverSealsWithPendingCommit"},
		comment: "Witness: the timer must seal a batch while a claimed slot is uncommitted, or AsBuilt never met that race."},
	{name: "RolloverCasLost", expect: "violated", constants: batchDesign(),
		checks:  []string{"INVARIANT RolloverCasNeverLost"},
		comment: "Witness: two claimers must race the rollover CAS and one must lose."},
	{name: "SpareFallback", expect: "violated", constants: batchDesign(),
		checks:  []string{"INVARIANT NoSpareFallback"},
		comment: "Witness: a claimer must find no spare after its spins and allocate."},
	{name: "SparePutBack", expect: "violated", constants: batchDesign(),
		checks:  []string{"INVARIANT NoSparePutBack"},
		comment: "Witness: a rollover loser must offer its successor back as the spare."},
	{name: "NoTimer", expect: "violated", checks: []string{"PROPERTY EventualAllDone", "CHECK_DEADLOCK FALSE"},
		constants: batchDesign(func(s *batchSetup) { s.UseTimer = false }),
		comment:   "Witness for EventualAllDone: without the timer, a batch short of Capacity never seals."},
	{name: "DispatchOnSealOnly", expect: "violated", checks: []string{"INVARIANT NoTornReads"},
		constants: batchDesign(twoCallers, func(s *batchSetup) { s.DispatchOnSealOnly = true }),
		comment:   "Mutation: a timer that dispatches on its seal alone must read an unwritten slot."},
	{name: "CommitIgnoresSealed", expect: "violated", checks: []string{"INVARIANT AtMostOnceDispatch"},
		constants: batchDesign(twoCallers, func(s *batchSetup) { s.CommitIgnoresSealed = true }),
		comment:   "Mutation: a committer that ignores sealed must dispatch one batch twice."},
	{name: "SpareByLoad", expect: "violated", checks: []string{"INVARIANT UniqueSlots"},
		constants: batchDesign(func(s *batchSetup) { s.SpareByLoad = true }),
		comment:   "Mutation: a rollover that reads the spare with Load must publish one batch twice, so two claimers own one slot."},
}
