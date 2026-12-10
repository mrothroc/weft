package maintenance

import "slices"

// Every coordinator uses the same total order, including when plans discover
// their roots and aliases in a different order. Enrollment never takes these
// locks, so a waiting coordinator cannot hold the short enrollment mutex.
func coordinatorKeys(intent Intent) []string {
	keys := []string{"plan:" + intent.ID}
	for _, interest := range intent.Interests {
		for _, root := range append([]string{interest.Root}, interest.Aliases...) {
			keys = append(keys, "root:"+root)
		}
		for _, source := range interest.Sources {
			keys = append(keys, "source:"+source)
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}
