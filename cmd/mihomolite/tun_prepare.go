package main

import (
	"context"
	"errors"
)

// Installation and connection remain separate authorizations. Production must
// not supply install until a protected installer and release root are provisioned.
// This coordinator deliberately has no default privileged implementation.
type tunPreparation struct {
	preflight    func(context.Context) error
	installed    func(context.Context) (bool, error)
	authenticate func(context.Context) error
	install      func(context.Context) error
	revalidate   func(context.Context) error
	connect      func(context.Context) error
}

func (p tunPreparation) run(ctx context.Context) error {
	check := func() error {
		if ctx.Err() != nil {
			return errConnectionCancelled
		}
		return nil
	}
	call := func(fn func(context.Context) error) error {
		if err := check(); err != nil {
			return err
		}
		if fn == nil {
			return errTunReleaseTrust
		}
		err := fn(ctx)
		if cancelled := check(); cancelled != nil {
			return cancelled
		}
		return err
	}
	if err := call(p.preflight); err != nil {
		return err
	}
	if p.installed == nil {
		return errTunReleaseTrust
	}
	matched, err := p.installed(ctx)
	if cancelled := check(); cancelled != nil {
		return cancelled
	}
	if err != nil {
		return err
	}
	if !matched {
		if err := call(p.authenticate); err != nil {
			return err
		}
		if err := call(p.install); err != nil {
			return err
		}
	}
	if err := call(p.revalidate); err != nil {
		return err
	}
	if p.connect == nil {
		return errors.New("TUN 连接入口未配置")
	}
	return call(p.connect)
}
