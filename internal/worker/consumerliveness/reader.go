package consumerliveness

import "context"

// Reader binds observations to the same project and owner as redispatch.
type Reader struct {
	root             string
	client           Client
	policy           Policy
	validateBindings func(string) error
}

func NewReader(root string, client Client, policy Policy, validateBindings func(string) error) *Reader {
	return &Reader{root: root, client: client, policy: policy, validateBindings: validateBindings}
}

func (r *Reader) Read(ctx context.Context) (Report, error) {
	if r.validateBindings != nil {
		if err := r.validateBindings("worker liveness"); err != nil {
			return Report{}, err
		}
	}
	return Evaluate(ctx, r.root, r.client, r.policy)
}
