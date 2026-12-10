package executor

import "context"

// SinkCheckpointStore reports writes through the session and delegates reads.
type SinkCheckpointStore struct {
	session *RunEventSession
	reader  CheckpointStore
}

func NewSinkCheckpointStore(s *RunEventSession, reader CheckpointStore) CheckpointStore {
	if reader == nil || s == nil {
		return nil
	}
	return PreserveInvocationScope(&SinkCheckpointStore{s, reader}, reader)
}
func (s *SinkCheckpointStore) SaveCheckpoint(ctx context.Context, cp GateCheckpoint) error {
	if cp.LeaseToken != s.session.binding.Lease.Token || cp.TaskID != s.session.binding.TaskID || (cp.ExecutionID != "" && cp.ExecutionID != s.session.binding.ExecutionID) {
		return ErrInvalidRunBinding
	}
	cp.LeaseToken = ""
	_, err := s.session.emit(ctx, "checkpoint_save", cp)
	return err
}
func (s *SinkCheckpointStore) DeleteCheckpoint(ctx context.Context, id string) error {
	if id != s.session.binding.TaskID {
		return ErrInvalidRunBinding
	}
	_, err := s.session.emit(ctx, "checkpoint_clear", map[string]string{"task_id": id})
	return err
}
func (s *SinkCheckpointStore) LoadCheckpoint(ctx context.Context, id string) (*GateCheckpoint, error) {
	return s.reader.LoadCheckpoint(ctx, id)
}
func (s *SinkCheckpointStore) ListCheckpoints(ctx context.Context) ([]GateCheckpoint, error) {
	return s.reader.ListCheckpoints(ctx)
}
