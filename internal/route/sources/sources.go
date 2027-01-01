// Package sources is where task sources register: each one is a Source
// with an integration.Spec (Area: integration.AreaTaskSource), the form of
// ref it owns, and New, which makes the route.TaskSource from the options
// and secrets a person gave it. A new task tracker is one file here (or a
// small package that registers in Default), its tests and one docs page
// (docs/integrations.md, "Add a task source").
//
// The helpers every source shares (the "Paths:" line, priority, refs) are
// in taskhelp, which route calls too; sourcetest is the conformance kit.
package sources

import (
	"context"
	"fmt"
	"sync"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// Source describes one kind of task source.
type Source struct {
	// Spec says what it is, what a person gives it and where its docs are.
	// Its Area is integration.AreaTaskSource.
	Spec integration.Spec
	// Ref is the form of ref it owns; no other source may own a ref of it.
	Ref taskhelp.Pattern
	// Examples are refs of that form, so the registry can check no other
	// source claims one of them (taskhelp.Conflicts).
	Examples []string
	// Keyed says its refs start with the key of the project it is set to
	// (taskhelp.Claim.Keyed).
	Keyed bool
	// New makes the source from the options and secrets a person gave,
	// keyed as the Spec names them. It fails, in plain words, when one is
	// missing or wrong. It reaches nothing yet: calls happen in Tasks and
	// Done, through client (the connection's own; nil for a source that
	// calls no service).
	New func(opts, secrets map[string]string, client *integration.Client) (route.TaskSource, error)
	// Place and Label are the keys of the options a form asks for after the
	// secret: where in the service the tasks are (a team, a project, a
	// list), and the label that marks them. "" when it has no such option.
	Place, Label string
	// Places lists what the secret can see to pick as Place, at most
	// MaxPlaces, from the other options; nil when a person gives the place
	// some other way (pastes its link).
	Places func(ctx context.Context, opts, secrets map[string]string, client *integration.Client) ([]taskhelp.Place, error)
}

// MaxPlaces is the most places a source lists: with that many, a person
// types the key.
const MaxPlaces = 100

// Placed is a TaskSource that can look up the place it is set to. Most
// services answer "no tasks" for a team or project the secret can't see, so
// without this a wrong one reads as one that is only empty.
type Placed interface {
	// Place is the place's name for a person. The error says what the
	// secret can't see, and what it can.
	Place(ctx context.Context) (string, error)
}

// Tracker is the Source of a tracker reached through a client, made by its
// package's own constructor.
func Tracker[T route.TaskSource](spec integration.Spec, ref taskhelp.Pattern, examples []string, make func(opts, secrets map[string]string, client *integration.Client) (T, error)) Source {
	return Source{Spec: spec, Ref: ref, Examples: examples, New: func(opts, secrets map[string]string, client *integration.Client) (route.TaskSource, error) {
		t, err := make(opts, secrets, client)
		if err != nil {
			return nil, err // never a nil *T in a non-nil interface
		}
		return t, nil
	}}
}

// Name is the Spec's name, which makes a Source an integration.Named.
func (s Source) Name() string { return s.Spec.Name }

// Registry holds the task sources by name. The zero value is ready to use
// and safe for concurrent use.
type Registry struct {
	mu  sync.Mutex // held while registering, so the conflict check sees every source
	reg integration.Registry[Source]
}

// Default is the registry the server reads; the built-in sources register
// in it.
var Default Registry

// Register adds s. It panics on a mistake that start-up should catch: a
// Spec that fails Check, an area that isn't task_source, no New, no ref
// form, or a ref form that another registered source also owns.
func (r *Registry) Register(s Source) {
	if err := s.check(); err != nil {
		panic("sources: " + err.Error())
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := checkClaims(append(r.claims(), s.claim())); err != nil {
		panic("sources: " + err.Error())
	}
	r.reg.Register(s)
}

func (s Source) check() error {
	if err := s.Spec.Check(); err != nil {
		return err
	}
	switch {
	case s.Spec.Area != integration.AreaTaskSource:
		return fmt.Errorf("%s: its area is %q, want %q", s.Spec.Name, s.Spec.Area, integration.AreaTaskSource)
	case s.New == nil:
		return fmt.Errorf("%s has no New", s.Spec.Name)
	case s.Ref.String() == "":
		return fmt.Errorf("%s says no form of ref it owns", s.Spec.Name)
	}
	return nil
}

func (s Source) claim() taskhelp.Claim {
	return taskhelp.Claim{Name: s.Spec.Name, Pattern: s.Ref, Examples: s.Examples, Keyed: s.Keyed}
}

// checkClaims is taskhelp.Conflicts, except that the built-in source's form
// may overlap a tracker's: its form is broad (it takes "ENG-12" as well as
// "mp-1a2b3c"), and route.Builtin.Others already refuses a ref another source
// owns, whether or not it is on. Two other sources may never overlap. The
// built-in's own examples are still checked, against its own form.
func checkClaims(claims []taskhelp.Claim) error {
	var others, builtin []taskhelp.Claim
	for _, c := range claims {
		if c.Name == config.SourceBuiltin {
			builtin = append(builtin, c)
		} else {
			others = append(others, c)
		}
	}
	if err := taskhelp.Conflicts(others); err != nil {
		return err
	}
	return taskhelp.Conflicts(builtin)
}

func (r *Registry) claims() []taskhelp.Claim {
	all := r.reg.All()
	out := make([]taskhelp.Claim, len(all))
	for i, s := range all {
		out[i] = s.claim()
	}
	return out
}

// Lookup returns the source registered under name.
func (r *Registry) Lookup(name string) (Source, bool) { return r.reg.Lookup(name) }

// Names returns the registered names, sorted.
func (r *Registry) Names() []string { return r.reg.Names() }

// All returns the registered sources in name order.
func (r *Registry) All() []Source { return r.reg.All() }

// CheckEnabled says what is wrong with turning on exactly the sources
// named: one that isn't registered, or two that own the same ref. Register
// already refuses a registered pair that overlaps, so this is for sources
// that were registered somewhere else, and for the message a person sees.
func (r *Registry) CheckEnabled(names []string) error {
	var claims []taskhelp.Claim
	for _, n := range names {
		s, ok := r.reg.Lookup(n)
		if !ok {
			return fmt.Errorf("task source %q isn't one Mergepace knows: pick one from %v", n, r.reg.Names())
		}
		claims = append(claims, s.claim())
	}
	return checkClaims(claims)
}

// NoOptions refuses any option or secret for a source that takes none.
func NoOptions(name string, opts, secrets map[string]string) error {
	if len(opts) > 0 || len(secrets) > 0 {
		return fmt.Errorf("the %s task source takes no options or secrets: remove them", name)
	}
	return nil
}
