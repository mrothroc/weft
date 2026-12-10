//go:build !unix

package enrollmentlock

import (
	"context"
	"errors"
)

var ErrIntegrity = errors.New("native enrollment exclusion unavailable")

type Lease struct{}

func (*Lease) CheckOwner() error                      { return ErrIntegrity }
func (*Lease) Close()                                 {}
func Provision(string) error                          { return ErrIntegrity }
func CheckExisting(string) error                      { return ErrIntegrity }
func Acquire(context.Context, string) (*Lease, error) { return nil, ErrIntegrity }

func (*Lease) BindJournal() error { return ErrIntegrity }
func (*Lease) Sync() error        { return ErrIntegrity }
