package maintenance

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// M0OwnerKey identifies a physical owner slot, not a role or lexical pathname.
type M0OwnerKey struct{ OwnerID, AttachmentIdentity string }
type M0OwnerBinding struct {
	Key           M0OwnerKey
	Target        public.MaintenanceTarget
	ImageSourceID string
	SourceIDs     []string
}
type M0OwnerRegistry struct {
	owners   []M0OwnerBinding
	sources  []public.MaintenanceSource
	targets  []public.MaintenanceTarget
	bySource map[string]M0OwnerBinding
}
type M0ProofView struct {
	Image, Export public.MaintenanceExport
	Rows          SourceRows
}
type M0EpochSlot struct {
	Owner            M0OwnerBinding
	Session          public.MaintenanceSession
	Image            public.MaintenanceExport
	ProofDigest      string
	OriginalReceipts []public.MaintenanceReceipt
}

// M0VectorError carries a closed redacted cause, never source paths or payloads.
type M0VectorError struct {
	Reason string
	Slot   int
}

func (e *M0VectorError) Error() string {
	reason := e.Reason
	switch reason {
	case "owner_missing", "owner_duplicate", "owner_binding", "owner_order", "proof_invalid", "epoch_mismatch", "image_epoch", "local_source", "witness_binding", "registry_order", "profile_revision":
	default:
		reason = "owner_binding"
	}
	return fmt.Sprintf("maintenance owner vector %s slot=%d", reason, e.Slot)
}
func m0VectorFailure(reason string, slot int) error {
	return &M0VectorError{Reason: reason, Slot: slot}
}
func compareM0Owner(a, b M0OwnerKey) int {
	if n := strings.Compare(a.OwnerID, b.OwnerID); n != 0 {
		return n
	}
	return strings.Compare(a.AttachmentIdentity, b.AttachmentIdentity)
}
func CheckM0OwnerOrder(keys []M0OwnerKey) error {
	for i := 1; i < len(keys); i++ {
		n := compareM0Owner(keys[i-1], keys[i])
		if n == 0 {
			return m0VectorFailure("owner_duplicate", i)
		}
		if n > 0 {
			return m0VectorFailure("owner_order", i)
		}
	}
	return nil
}

// CheckM0BeginRegistries must run over the whole inactive composition before
// its first Begin. Manifest equality alone does not bind original array order.
func CheckM0BeginRegistries(requests []public.MaintenanceRequest) error {
	if len(requests) == 0 {
		return m0VectorFailure("owner_missing", -1)
	}
	for i, p := range requests {
		if !reflect.DeepEqual(p.Sources, requests[0].Sources) || !reflect.DeepEqual(p.Targets, requests[0].Targets) {
			return m0VectorFailure("registry_order", i)
		}
	}
	return nil
}
func BuildM0OwnerRegistry(sources []public.MaintenanceSource, targets []public.MaintenanceTarget) (M0OwnerRegistry, error) {
	r := M0OwnerRegistry{bySource: map[string]M0OwnerBinding{}}
	// Freeze nested opaque bytes as well as the outer slices.
	raw, err := json.Marshal(sources)
	if err != nil {
		return r, m0VectorFailure("owner_binding", -1)
	}
	if err = json.Unmarshal(raw, &r.sources); err != nil {
		return r, m0VectorFailure("owner_binding", -1)
	}
	r.targets = slices.Clone(targets)
	slots := map[M0OwnerKey]*M0OwnerBinding{}
	targetKeys := map[public.MaintenanceTarget]M0OwnerKey{}
	seen := map[string]bool{}
	for _, s := range r.sources {
		key := M0OwnerKey{s.OwnerID, s.Identity}
		target := public.MaintenanceTarget{OwnerID: s.OwnerID, StoreID: s.StoreID, Root: s.Root}
		if s.Identity == "" || seen[s.SourceID] {
			return r, m0VectorFailure("owner_duplicate", -1)
		}
		seen[s.SourceID] = true
		if prior, ok := targetKeys[target]; ok && prior != key {
			return r, m0VectorFailure("owner_binding", -1)
		}
		targetKeys[target] = key
		owner := slots[key]
		if owner == nil {
			owner = &M0OwnerBinding{Key: key, Target: target}
			slots[key] = owner
		}
		if owner.Target != target {
			return r, m0VectorFailure("owner_binding", -1)
		}
		switch s.OwnerID {
		case "native-history":
			if s.StoreID != s.Identity || (s.SourceID != "history:"+s.Identity && s.SourceID != "admission:"+s.Identity && s.SourceID != "adhoc:"+s.Identity) {
				return r, m0VectorFailure("owner_binding", -1)
			}
			if s.SourceID == "history:"+s.Identity {
				owner.ImageSourceID = s.SourceID
			}
		case "provider":
			if s.SourceID != "provider:"+s.Identity {
				return r, m0VectorFailure("owner_binding", -1)
			}
			owner.ImageSourceID = s.SourceID
		default:
			return r, m0VectorFailure("owner_binding", -1)
		}
		owner.SourceIDs = append(owner.SourceIDs, s.SourceID)
	}
	declared := map[public.MaintenanceTarget]bool{}
	for _, target := range targets {
		if declared[target] {
			return r, m0VectorFailure("owner_duplicate", -1)
		}
		declared[target] = true
		if _, ok := targetKeys[target]; !ok {
			return r, m0VectorFailure("owner_missing", -1)
		}
	}
	for _, owner := range slots {
		if !declared[owner.Target] || owner.ImageSourceID == "" {
			return r, m0VectorFailure("owner_missing", -1)
		}
		expected := 1
		if owner.Key.OwnerID == "native-history" {
			expected = 3
		}
		if len(owner.SourceIDs) != expected {
			return r, m0VectorFailure("owner_missing", -1)
		}
		slices.Sort(owner.SourceIDs)
		r.owners = append(r.owners, *owner)
		for _, id := range owner.SourceIDs {
			r.bySource[id] = *owner
		}
	}
	if len(r.owners) == 0 {
		return r, m0VectorFailure("owner_missing", -1)
	}
	slices.SortFunc(r.owners, func(a, b M0OwnerBinding) int { return compareM0Owner(a.Key, b.Key) })
	return r, nil
}
func (r M0OwnerRegistry) Owners() []M0OwnerBinding {
	out := slices.Clone(r.owners)
	for i := range out {
		out[i].SourceIDs = slices.Clone(out[i].SourceIDs)
	}
	return out
}
func (r M0OwnerRegistry) OwnerFor(id string) (M0OwnerBinding, error) {
	owner, ok := r.bySource[id]
	if !ok {
		return owner, m0VectorFailure("owner_binding", -1)
	}
	owner.SourceIDs = slices.Clone(owner.SourceIDs)
	return owner, nil
}
func m0VectorHash(value any) string {
	raw, _ := json.Marshal(value)
	return public.MaintenanceBytesDigest(raw)
}
func m0VectorEpoch(value string) (int64, bool) {
	n, e := strconv.ParseInt(value, 10, 64)
	return n, e == nil && n > 0 && strconv.FormatInt(n, 10) == value
}
func CheckM0IssuerSession(slot M0EpochSlot, actual public.MaintenanceSession) error {
	expected := slot.Session
	if actual.Target != expected.Target || actual.Plan != expected.Plan || actual.SessionID != expected.SessionID || actual.PrincipalID != expected.PrincipalID {
		return m0VectorFailure("witness_binding", -1)
	}
	if actual.Epoch != expected.Epoch {
		return m0VectorFailure("epoch_mismatch", -1)
	}
	if _, ok := m0VectorEpoch(actual.Epoch); !ok {
		return m0VectorFailure("epoch_mismatch", -1)
	}
	return nil
}
func DecodeM0EpochVector(registry M0OwnerRegistry, scope public.MaintenanceSession, views []M0ProofView) ([]M0EpochSlot, error) {
	keys := make([]M0OwnerKey, 0, len(views))
	for _, view := range views {
		owner, err := registry.OwnerFor(view.Export.SourceID)
		if err != nil {
			return nil, err
		}
		keys = append(keys, owner.Key)
	}
	if err := CheckM0OwnerOrder(keys); err != nil {
		return nil, err
	}
	present := map[M0OwnerKey]bool{}
	for _, key := range keys {
		present[key] = true
	}
	for i, owner := range registry.owners {
		if !present[owner.Key] {
			return nil, m0VectorFailure("owner_missing", i)
		}
	}
	out := make([]M0EpochSlot, 0, len(views))
	for i, view := range views {
		slot, err := decodeM0EpochSlot(registry, scope, view, i)
		if err != nil {
			return nil, err
		}
		out = append(out, slot)
	}
	return out, nil
}
func decodeM0EpochSlot(registry M0OwnerRegistry, scope public.MaintenanceSession, v M0ProofView, index int) (M0EpochSlot, error) {
	owner, err := registry.OwnerFor(v.Export.SourceID)
	slot := M0EpochSlot{Owner: owner, Image: v.Image, ProofDigest: v.Export.DatasetDigest}
	bad := func() (M0EpochSlot, error) { return slot, m0VectorFailure("proof_invalid", index) }
	if err != nil {
		return slot, err
	}
	if v.Export.SourceID != owner.ImageSourceID || v.Export.Issuer != owner.Target || v.Image.Issuer != owner.Target || v.Image.SourceIdentity != owner.Key.AttachmentIdentity || v.Rows.SourceID != v.Export.SourceID || len(v.Rows.Records) == 0 {
		return bad()
	}
	image := m0VectorHash([]any{1, v.Image.Issuer, v.Image.PlanID, v.Image.ManifestDigest, v.Image.SourceIdentity, v.Image.ArtifactID, v.Image.ArtifactDigest})
	if v.Export.SnapshotID != "m0v:"+m0VectorHash([]any{1, v.Export.SourceID, "session-proof", image}) || v.Export.DatasetDigest != m0VectorHash([]any{1, v.Export.SourceID, "session-proof", image, m0VectorHash(v.Rows)}) {
		return bad()
	}
	var begin, resume *public.MaintenanceResult
	for i, raw := range v.Rows.Records {
		if i >= len(v.Rows.RecordFormats) || i >= len(v.Rows.RecordIDs) || i >= len(v.Rows.Ordinals) || v.Rows.Ordinals[i] != uint64(i) {
			return bad()
		}
		method := v.Rows.RecordFormats[i]
		if method != public.MethodMaintenanceSessionBegin && method != public.MethodMaintenanceSessionResume {
			return bad()
		}
		r, e := public.DecodeMaintenanceResult(method, raw)
		if e != nil || len(r.Receipts) != 1 {
			return bad()
		}
		receipt := r.Receipts[0]
		epoch, ok := m0VectorEpoch(r.Session.Epoch)
		if !ok || r.Session.Target != owner.Target || r.Session.Plan != v.Export.Checkpoint.Plan || r.Session.Plan.PlanID != scope.Plan.PlanID || r.Session.Plan.ManifestDigest != scope.Plan.ManifestDigest || r.Session.SessionID != scope.SessionID || r.Session.PrincipalID != scope.PrincipalID || receipt.Epoch != r.Session.Epoch || r.Session.Plan.Digest != r.Payload.Digest || receipt.PayloadDigest != r.Payload.Digest || v.Rows.RecordIDs[i] != method+":"+public.MaintenanceBytesDigest(raw) {
			return bad()
		}
		request := public.MaintenanceRequest{Version: 1, Session: r.Session, OperationID: receipt.OperationID, Payload: r.Payload}
		if method == public.MethodMaintenanceSessionBegin {
			if begin != nil || epoch != 1 {
				return bad()
			}
			request.Session.Epoch = "0"
			request.Sources = registry.sources
			request.Targets = registry.targets
			begin = &r
		} else {
			if resume != nil || epoch <= 1 {
				return bad()
			}
			request.Session.Epoch = strconv.FormatInt(epoch-1, 10)
			resume = &r
		}
		if _, e = public.DecodeMaintenanceResponse(method, request, raw); e != nil {
			return bad()
		}
		digest, e := public.MaintenanceRequestDigest(method, request)
		if e != nil || digest != receipt.CommandDigest {
			return bad()
		}
		digest, e = public.MaintenanceResultDigest(method, r)
		if e != nil || digest != receipt.ResultDigest {
			return bad()
		}
		for _, head := range receipt.AfterCheckpoints {
			expected, e := public.MaintenanceCheckpointDigest(head)
			if e != nil || expected != head.Digest || head.Target != owner.Target || head.Plan != r.Session.Plan {
				return bad()
			}
		}
		slot.OriginalReceipts = append(slot.OriginalReceipts, receipt)
	}
	if begin == nil {
		return bad()
	}
	slot.Session = begin.Session
	if resume != nil {
		if resume.Session.Plan != begin.Session.Plan {
			return bad()
		}
		slot.Session = resume.Session
	}
	return slot, nil
}
