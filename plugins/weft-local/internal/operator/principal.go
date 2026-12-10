package operator

import (
	"os"
	"strconv"
	"strings"
)

const LocalUIDRule = "local_euid_without_worker_credential_v1"

// Principal identifies the local process account at the operation boundary.
func Principal(uid int) (string, bool) {
	if uid < 0 || os.Getenv("WEFT_WORKER_CREDENTIAL") != "" {
		return "", false
	}
	return "uid:" + strconv.Itoa(uid), true
}

func ValidPrincipal(principal string) bool {
	value, ok := strings.CutPrefix(principal, "uid:")
	uid, err := strconv.Atoi(value)
	return ok && err == nil && uid >= 0 && strconv.Itoa(uid) == value
}
