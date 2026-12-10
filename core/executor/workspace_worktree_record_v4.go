package executor

// Frozen v4 schema: historical records cannot acquire attribution fields.
type externalEffectRecordV4 struct {
	Scope          string `json:"scope"`
	Ordinal        uint64 `json:"ordinal"`
	Status         string `json:"status"`
	Stage          string `json:"stage"`
	Visit          uint64 `json:"visit"`
	ConfigDigest   string `json:"config_digest"`
	BaselineDigest string `json:"baseline_digest"`
	PostDigest     string `json:"post_digest"`
}

type worktreeRecordV4 struct {
	worktreeRecordV3
	ExternalEffect *externalEffectRecordV4 `json:"external_effect,omitempty"`
}

func (r WorktreeRecord) v4() worktreeRecordV4 {
	v := worktreeRecordV4{worktreeRecordV3: worktreeRecordV3{RunID: r.RunID, worktreeRecordV2: r.v2()}}
	if e := r.ExternalEffect; e != nil {
		v.ExternalEffect = &externalEffectRecordV4{e.Scope, e.Ordinal, e.Status, e.Stage, e.Visit, e.ConfigDigest, e.BaselineDigest, e.PostDigest}
	}
	return v
}

func (r worktreeRecordV4) current() WorktreeRecord {
	v := r.worktreeRecordV2.current()
	v.RunID = r.RunID
	if e := r.ExternalEffect; e != nil {
		v.ExternalEffect = &ExternalEffectRecord{Scope: e.Scope, Ordinal: e.Ordinal, Status: e.Status, Stage: e.Stage, Visit: e.Visit, ConfigDigest: e.ConfigDigest, BaselineDigest: e.BaselineDigest, PostDigest: e.PostDigest}
	}
	return v
}
