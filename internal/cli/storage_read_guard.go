package cli

import "wefthq.dev/weft/internal/readverb"

func isStorageReadVerb(verb string) bool { return readverb.IsRead(verb) }
