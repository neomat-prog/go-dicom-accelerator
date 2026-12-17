package source

import (
	"cmp"
	"slices"
	"strings"
)

func SortSeriesList(seriesList []SeriesInfo) {
	slices.SortStableFunc(seriesList, func(a, b SeriesInfo) int {
		return cmp.Compare(a.SeriesInstanceUID, b.SeriesInstanceUID)
	})
}

// SortInstanceInfos orders instances by InstanceNumber when available, then by
// SOPInstanceUID. UIDs are compared numerically, so "1.2.9" precedes "1.2.10".
func SortInstanceInfos(instances []InstanceInfo) {
	slices.SortStableFunc(instances, func(a, b InstanceInfo) int {
		if a.HasInstanceNumber != b.HasInstanceNumber {
			if a.HasInstanceNumber {
				return -1
			}
			return 1
		}
		if a.HasInstanceNumber && a.InstanceNumber != b.InstanceNumber {
			return cmp.Compare(a.InstanceNumber, b.InstanceNumber)
		}
		return compareUIDs(a.Ref.SOPInstanceUID, b.Ref.SOPInstanceUID)
	})
}

func compareUIDs(a, b string) int {
	return slices.CompareFunc(strings.Split(a, "."), strings.Split(b, "."), func(a, b string) int {
		// Components have no leading zeros, so the longer number is larger.
		return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
	})
}
