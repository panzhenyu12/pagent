//go:build !experiments

package main

import "github.com/panzhenyu12/pagent/internal/agent"

func resolveExperiments(_ *bool, _ *string) (sessionFactory, bool) {
	return agent.NewSession, false
}
