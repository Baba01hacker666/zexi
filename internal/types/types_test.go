package types_test

import (
	"testing"

	"zexi/internal/types"
)

func TestDerefStripsRefsAndPointers(t *testing.T) {
	inner := types.PtrTo(types.RefTo(types.I32T, true))
	if got := types.Deref(inner); got != types.I32T {
		t.Fatalf("Deref = %v, want i32", got)
	}
	if got := types.Deref(nil); got != nil {
		t.Fatalf("Deref(nil) = %v, want nil", got)
	}
}

func TestSliceElem(t *testing.T) {
	sl := &types.Type{Kind: types.Slice, Elem: types.U8T}
	if got := types.SliceElem(sl); got != types.U8T {
		t.Fatalf("SliceElem(slice) = %v, want u8", got)
	}
	ref := types.RefTo(sl, false)
	if got := types.SliceElem(ref); got != types.U8T {
		t.Fatalf("SliceElem(&slice) = %v, want u8", got)
	}
	if got := types.SliceElem(types.I32T); got != nil {
		t.Fatalf("SliceElem(i32) = %v, want nil", got)
	}
}

func TestBorrowIterElem(t *testing.T) {
	arr := &types.Type{Kind: types.Array, Elem: types.I64T, Len: 4}
	if got := types.BorrowIterElem(types.RefTo(arr, false)); got != types.I64T {
		t.Fatalf("BorrowIterElem(&array) = %v, want i64", got)
	}
	vec := &types.Type{Kind: types.VecKind, Elem: types.StringT}
	if got := types.BorrowIterElem(types.RefTo(vec, false)); got != types.StringT {
		t.Fatalf("BorrowIterElem(&Vec) = %v, want String", got)
	}
	// A plain slice is already a shared borrow; iteration yields elements.
	sl := &types.Type{Kind: types.Slice, Elem: types.I64T}
	if got := types.BorrowIterElem(sl); got != nil {
		t.Fatalf("BorrowIterElem(slice) = %v, want nil", got)
	}
}
