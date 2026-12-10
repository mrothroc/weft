package worker

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	fileCredentialDir  = ".weft/workers"
	fileCredentialPerm = 0o600
)

// FileCredentialSource stores worker credentials under ~/.weft/workers.
type FileCredentialSource struct {
	WorkerID string
}

type FileSource = FileCredentialSource

var _ Source = FileCredentialSource{}

// NewFileCredentialSource returns a file-backed credential source for workerID.
func NewFileCredentialSource(workerID string) Source {
	return FileCredentialSource{WorkerID: workerID}
}

// Load reads and decodes the worker credential from ~/.weft/workers/WORKER_ID.json.
func (s FileCredentialSource) Load() (Credential, error) {
	path, err := s.pathForWorkerID(s.WorkerID)
	if err != nil {
		return Credential{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Credential{}, fmt.Errorf("worker credential file not found for worker %q", s.WorkerID)
		}
		return Credential{}, fmt.Errorf("load worker credential file: %w", err)
	}

	var credential Credential
	if err := json.Unmarshal(raw, &credential); err != nil {
		return Credential{}, fmt.Errorf("decode worker credential file: %w", err)
	}
	return credential, nil
}

// Save encodes and persists the worker credential to ~/.weft/workers/WORKER_ID.json.
func (s FileCredentialSource) Save(credential Credential) error {
	if err := credential.Admit(); err != nil {
		return err
	}
	workerID := s.WorkerID
	if workerID == "" {
		workerID = credential.WorkerID
	}
	path, err := s.pathForWorkerID(workerID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create worker credential directory: %w", err)
	}

	raw, err := json.Marshal(credential)
	if err != nil {
		return fmt.Errorf("encode worker credential file: %w", err)
	}
	if err := os.WriteFile(path, raw, fileCredentialPerm); err != nil {
		return fmt.Errorf("save worker credential file: %w", err)
	}
	if err := os.Chmod(path, fileCredentialPerm); err != nil {
		return fmt.Errorf("set worker credential file permissions: %w", err)
	}
	return nil
}

// Delete removes the worker credential file.
func (s FileCredentialSource) Delete() error {
	path, err := s.pathForWorkerID(s.WorkerID)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("delete worker credential file: %w", err)
	}
	return nil
}

func (s FileCredentialSource) pathForWorkerID(workerID string) (string, error) {
	if err := validateFileCredentialWorkerID(workerID); err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory for worker credential file: %w", err)
	}
	return filepath.Join(home, fileCredentialDir, workerID+".json"), nil
}

func validateFileCredentialWorkerID(workerID string) error {
	if workerID == "" {
		return fmt.Errorf("worker ID is required for file credential source")
	}
	if strings.ContainsAny(workerID, `/\`) {
		return fmt.Errorf("worker ID %q is not valid for file credential source", workerID)
	}
	return nil
}
