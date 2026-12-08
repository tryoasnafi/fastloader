package word

import "testing"

var boundaryCounts = []uint64{0, 1, 2, 63, 64, MaxCapacity - 1, MaxCapacity}

func TestWord(t *testing.T) {
	t.Run("Unpack returns every in-range field Pack stored", func(t *testing.T) {
		for _, sealed := range []bool{false, true} {
			for _, written := range boundaryCounts {
				for _, claimed := range append(boundaryCounts, 1<<32-1) {
					s, w, c := Unpack(Pack(sealed, written, claimed))
					if s != sealed || w != written || c != claimed {
						t.Fatalf("Unpack(Pack(%v, %d, %d)) = %v, %d, %d", sealed, written, claimed, s, w, c)
					}
				}
			}
		}
	})

	t.Run("ClaimStep adds one claim and seals exactly at the last slot", func(t *testing.T) {
		for _, capacity := range []uint64{1, 2, 64, MaxCapacity} {
			for _, claimed := range boundaryCounts {
				if claimed >= capacity {
					continue
				}
				for _, written := range boundaryCounts {
					if written > claimed {
						continue
					}
					s, w, c := Unpack(ClaimStep(capacity, Pack(false, written, claimed)))
					if c != claimed+1 || w != written || s != (claimed+1 == capacity) {
						t.Fatalf("cap %d: ClaimStep(%d, %d) = sealed %v, written %d, claimed %d",
							capacity, written, claimed, s, w, c)
					}
				}
			}
		}
	})

	t.Run("commit adds one write and completes only a sealed batch", func(t *testing.T) {
		for _, sealed := range []bool{false, true} {
			for _, claimed := range boundaryCounts {
				for _, written := range boundaryCounts {
					if written >= claimed {
						continue
					}
					got := Pack(sealed, written, claimed) + WrittenOne
					if want := Pack(sealed, written+1, claimed); got != want {
						t.Fatalf("commit(%v, %d, %d) = %#x, want %#x", sealed, written, claimed, got, want)
					}
					if Complete(got) != (sealed && written+1 == claimed) {
						t.Fatalf("Complete after commit(%v, %d, %d) = %v", sealed, written, claimed, Complete(got))
					}
				}
			}
		}
	})

	t.Run("timer seal keeps both counts", func(t *testing.T) {
		for _, sealed := range []bool{false, true} {
			for _, claimed := range boundaryCounts {
				for _, written := range boundaryCounts {
					if written > claimed {
						continue
					}
					got := Pack(sealed, written, claimed) | SealedBit
					if want := Pack(true, written, claimed); got != want {
						t.Fatalf("seal(%v, %d, %d) = %#x, want %#x", sealed, written, claimed, got, want)
					}
					if Complete(got) != (written == claimed) {
						t.Fatalf("Complete after seal(%v, %d, %d) = %v", sealed, written, claimed, Complete(got))
					}
				}
			}
		}
	})

	t.Run("a capacity of MaxCapacity+1 carries the last commit into the sealed bit", func(t *testing.T) {
		got := Pack(false, MaxCapacity, MaxCapacity+1) + WrittenOne
		if want := Pack(true, 0, MaxCapacity+1); got != want {
			t.Fatalf("last commit at MaxCapacity+1 = %#x, want the carry %#x", got, want)
		}
	})
}

func FuzzWordOps(f *testing.F) {
	f.Add(uint32(3), []byte{0, 1, 0, 1, 2, 0, 1})
	f.Add(uint32(1), []byte{0, 1, 2})
	f.Fuzz(func(t *testing.T, capacity uint32, ops []byte) {
		capacity = capacity%MaxCapacity + 1
		var model struct {
			sealed           bool
			written, claimed uint64
		}
		state := uint64(0)
		for _, op := range ops {
			switch op % 3 {
			case 0:
				if model.sealed {
					continue
				}
				state = ClaimStep(uint64(capacity), state)
				model.claimed++
				model.sealed = model.claimed == uint64(capacity)
			case 1:
				if model.written >= model.claimed {
					continue
				}
				state += WrittenOne
				model.written++
			case 2:
				state |= SealedBit
				model.sealed = true
			}
			if s, w, c := Unpack(state); s != model.sealed || w != model.written || c != model.claimed {
				t.Fatalf("op %d: state %#x unpacks to %v %d %d, model %+v", op%3, state, s, w, c, model)
			}
		}
	})
}
