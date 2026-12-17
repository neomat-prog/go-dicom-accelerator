package source

import (
	"slices"
	"testing"
)

func TestSortInstanceInfos(t *testing.T) {
	uid := func(s string) InstanceInfo {
		return InstanceInfo{Ref: InstanceRef{SOPInstanceUID: s}}
	}
	numbered := func(s string, n int) InstanceInfo {
		info := uid(s)
		info.InstanceNumber, info.HasInstanceNumber = n, true
		return info
	}

	tests := []struct {
		name string
		in   []InstanceInfo
		want []string
	}{
		{
			name: "UIDs sort numerically",
			in:   []InstanceInfo{uid("1.2.10"), uid("1.2.2"), uid("1.2.1"), uid("1.2")},
			want: []string{"1.2", "1.2.1", "1.2.2", "1.2.10"},
		},
		{
			name: "components larger than 64 bits",
			in:   []InstanceInfo{uid("2.100000000000000000000000000000"), uid("2.99999999999999999999999999999")},
			want: []string{"2.99999999999999999999999999999", "2.100000000000000000000000000000"},
		},
		{
			name: "instance number wins over UID",
			in:   []InstanceInfo{uid("1.0"), numbered("1.1", 2), numbered("1.2", 1)},
			want: []string{"1.2", "1.1", "1.0"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			SortInstanceInfos(tt.in)
			got := make([]string, len(tt.in))
			for i, info := range tt.in {
				got[i] = info.Ref.SOPInstanceUID
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}
