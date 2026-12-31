package buffer

import (
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
)

func TestLRUKEvictsColdFramesFirstThenLargestDistance(t *testing.T) {
	r := NewLRUKReplacerWithK(7, 2)

	// First access round: frames 0..5 at timestamps 1..6.
	for f := common.FrameID(0); f < 6; f++ {
		r.RecordAccess(f)
		r.SetEvictable(f, true)
	}
	// Second round for frames 0..2 at timestamps 7..9.
	for f := common.FrameID(0); f < 3; f++ {
		r.RecordAccess(f)
	}

	// Frames 3,4,5 have only one access (infinite distance): they go first,
	// oldest last access first. Then frames 0,1,2 all have distance 6 and
	// are evicted by oldest last access.
	want := []common.FrameID{3, 4, 5, 0, 1, 2}
	for i, w := range want {
		got, ok := r.Evict()
		if !ok {
			t.Fatalf("Evict #%d returned no victim, want frame %d", i, w)
		}
		if got != w {
			t.Fatalf("Evict #%d = frame %d, want frame %d", i, got, w)
		}
	}
	if _, ok := r.Evict(); ok {
		t.Fatalf("Evict on an empty replacer should fail")
	}
	if r.Size() != 0 {
		t.Fatalf("Size = %d, want 0", r.Size())
	}
}

func TestLRUKSkipsPinnedFrames(t *testing.T) {
	r := NewLRUKReplacerWithK(3, 2)
	for f := common.FrameID(0); f < 3; f++ {
		r.RecordAccess(f)
	}
	// Only frame 1 is evictable; frames 0 and 2 are still pinned.
	r.SetEvictable(1, true)
	if r.Size() != 1 {
		t.Fatalf("Size = %d, want 1", r.Size())
	}
	got, ok := r.Evict()
	if !ok || got != 1 {
		t.Fatalf("Evict = (%d, %v), want (1, true)", got, ok)
	}
	if _, ok := r.Evict(); ok {
		t.Fatalf("Evict should fail when the only remaining frames are pinned")
	}
}

func TestLRUKWithK1BehavesLikeLRU(t *testing.T) {
	r := NewLRUKReplacerWithK(3, 1)
	// Access order 2, 0, 1 => 2 is least recently used.
	for _, f := range []common.FrameID{2, 0, 1} {
		r.RecordAccess(f)
		r.SetEvictable(f, true)
	}
	// Touch frame 2 again: now 0 is the least recently used.
	r.RecordAccess(2)

	want := []common.FrameID{0, 1, 2}
	for i, w := range want {
		got, ok := r.Evict()
		if !ok || got != w {
			t.Fatalf("Evict #%d = (%d, %v), want (%d, true)", i, got, ok, w)
		}
	}
}

func TestLRUKRemoveOnlyAffectsEvictableFrames(t *testing.T) {
	r := NewLRUKReplacerWithK(3, 2)
	r.RecordAccess(0)
	r.RecordAccess(1)
	r.RecordAccess(2)
	r.SetEvictable(0, true)
	r.SetEvictable(1, true)

	if ok := r.Remove(2); ok {
		t.Fatalf("Remove on a pinned frame should return false")
	}
	if r.Size() != 2 {
		t.Fatalf("Size after removing pinned frame = %d, want 2", r.Size())
	}
	if ok := r.Remove(0); !ok {
		t.Fatalf("Remove on an evictable frame should return true")
	}
	if r.Size() != 1 {
		t.Fatalf("Size after removal = %d, want 1", r.Size())
	}
	if ok := r.Remove(0); ok {
		t.Fatalf("Removing a frame twice should return false")
	}
	got, ok := r.Evict()
	if !ok || got != 1 {
		t.Fatalf("Evict = (%d, %v), want (1, true)", got, ok)
	}
}

func TestLRUKSetEvictableIsIdempotent(t *testing.T) {
	r := NewLRUKReplacerWithK(2, 2)
	r.RecordAccess(0)
	r.SetEvictable(0, true)
	r.SetEvictable(0, true)
	if r.Size() != 1 {
		t.Fatalf("Size = %d, want 1 after repeated SetEvictable(true)", r.Size())
	}
	r.SetEvictable(0, false)
	r.SetEvictable(0, false)
	if r.Size() != 0 {
		t.Fatalf("Size = %d, want 0 after repeated SetEvictable(false)", r.Size())
	}
}

func TestLRUKRejectsOutOfRangeFrame(t *testing.T) {
	r := NewLRUKReplacerWithK(2, 2)
	defer func() {
		if recover() == nil {
			t.Fatalf("RecordAccess with an out-of-range frame should panic")
		}
	}()
	r.RecordAccess(5)
}
