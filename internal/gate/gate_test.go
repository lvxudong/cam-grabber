package gate

import "testing"

type in struct {
	no  uint32
	key bool
}

func run(seq []in) ([]bool, *Gate) {
	g := New()
	var out []bool
	for _, f := range seq {
		out = append(out, g.Video(f.no, f.key))
	}
	return out, g
}

func eq(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestGate(t *testing.T) {
	cases := []struct {
		name      string
		seq       []in
		want      []bool
		lost, dup uint64
	}{
		{"首帧是P帧要等关键帧", []in{{2, false}, {3, false}, {4, true}, {5, false}}, []bool{false, false, true, true}, 0, 0},
		{"跳号进入resync", []in{{1, true}, {2, false}, {4, false}, {5, false}, {6, true}}, []bool{true, true, false, false, true}, 1, 0},
		{"回退视为重复", []in{{1, true}, {10, false}, {9, false}, {11, false}}, []bool{true, false, false, false}, 8, 1},
		{"跳号恰好落在关键帧", []in{{1, true}, {3, true}, {4, false}}, []bool{true, true, true}, 1, 0},
		{"帧号回绕", []in{{0xFFFFFFFF, true}, {0, false}, {1, false}}, []bool{true, true, true}, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, g := run(tc.seq)
			if !eq(got, tc.want) || g.Lost != tc.lost || g.Dup != tc.dup {
				t.Fatalf("got %v lost=%d dup=%d", got, g.Lost, g.Dup)
			}
		})
	}
}
