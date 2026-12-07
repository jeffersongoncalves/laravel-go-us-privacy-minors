package usprivacyminors_test

import (
	"context"
	"slices"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"github.com/jeffersongoncalves/laravel-go-privacy"
	usprivacy "github.com/jeffersongoncalves/laravel-go-us-privacy"
	minors "github.com/jeffersongoncalves/laravel-go-us-privacy-minors"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newApp(t *testing.T, treatUnknown string) (*laraveltest.Client, context.Context, *minors.Package) {
	t.Helper()
	client := laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{usprivacy.New(), minors.New()},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/adults", func(*web.Request) *web.Response { return web.Text("hello") }).
				Middleware(minors.EnsureVerifiedAdult{})
		}},
	}, laraveltest.Env(map[string]string{
		"DATABASE_URL": "sqlite::memory:",
		"US_PRIVACY_MINORS_TREAT_UNKNOWN_AS_MINOR": treatUnknown,
	}), laraveltest.RefreshDatabase)
	ctx := client.Context()
	return client, ctx, minors.From(ctx)
}

func state(code string) *usprivacy.StateRules {
	s, _ := usprivacy.New().State(code)
	return &s
}

func TestConsentByAgeAndParent(t *testing.T) {
	client, ctx, m := newApp(t, "false")
	co := state("CO")
	ana, dad, teen, bob := privacy.NewSubject("User", 1), privacy.NewSubject("User", 2), privacy.NewSubject("User", 3), privacy.NewSubject("User", 4)

	if _, known, _ := m.Age(ctx, &ana); known || must(m.NeedsParent(ctx, &ana)) {
		t.Error("unknown age, actual knowledge only")
	}
	if !must(m.Allows(ctx, &ana, co)) || !must(m.Allows(ctx, nil, co)) {
		t.Error("unknown allows")
	}
	if _, err := m.Assure(ctx, ana, 131, minors.Document, ""); err == nil {
		t.Error("invalid age")
	}

	must(m.Assure(ctx, ana, 30, minors.SelfDeclaration, ""))
	must(m.Assure(ctx, ana, 12, minors.Document, "idnow"))
	if age, _, _ := m.Age(ctx, &ana); age != 12 {
		t.Errorf("age = %d, reliable result wins", age)
	}
	if !must(m.NeedsParent(ctx, &ana)) || must(m.Allows(ctx, &ana, co)) {
		t.Error("under 13")
	}
	if _, err := m.OptIn(ctx, ana, nil); err == nil {
		t.Error("under 13 needs a parent")
	}
	pending := must(minors.Link(ctx, ana, dad, "father", false))
	if _, err := m.OptIn(ctx, ana, &pending); err == nil {
		t.Error("unverified link")
	}
	other := must(minors.Link(ctx, teen, dad, "", true))
	if _, err := m.OptIn(ctx, ana, &other); err == nil {
		t.Error("another minor's link")
	}
	ok(t, minors.VerifyLink(ctx, &pending))
	if !slices.Equal(must(minors.Guardians(ctx, ana)), []privacy.Subject{dad}) {
		t.Error("guardians")
	}
	must(m.OptIn(ctx, ana, &pending))
	if !must(m.Allows(ctx, &ana, co)) {
		t.Error("parent consented")
	}

	must(m.Assure(ctx, teen, 16, minors.OSSignal, ""))
	if !must(m.IsMinorUnder(ctx, &teen, co)) || must(m.IsMinorUnder(ctx, &teen, state("VA"))) ||
		must(m.IsMinorUnder(ctx, &teen, state("OR"))) || must(m.IsMinorUnder(ctx, &teen, nil)) || must(m.NeedsParent(ctx, &teen)) {
		t.Error("16: minor in Colorado (under 18) only")
	}
	if !slices.Equal(must(m.WithoutOptIn(ctx, co)), []privacy.Subject{teen}) || len(must(m.WithoutOptIn(ctx, nil))) != 0 {
		t.Error("without opt-in")
	}
	client.Command("us-privacy:minors --state=CO").AssertSuccessful().
		AssertOutputContains("1 minor(s) without consent under Colorado.").AssertOutputContains("User#3 age 16 consent by minor")
	must(m.OptIn(ctx, teen, nil))
	if !must(m.HasOptedIn(ctx, teen)) || !must(m.Allows(ctx, &teen, co)) {
		t.Error("teen consented")
	}
	if must(m.Allows(ctx, &teen, state("MD"))) {
		t.Error("Maryland bans it under 18, consent or not")
	}
	if len(must(m.WithoutOptIn(ctx, co))) != 0 {
		t.Error("consented")
	}
	ok(t, minors.RevokeOptIn(ctx, teen))
	if must(m.Allows(ctx, &teen, co)) || !must(m.Allows(ctx, &teen, state("VA"))) {
		t.Error("revoked")
	}

	must(m.Assure(ctx, bob, 12, minors.SelfDeclaration, ""))
	if !must(m.NeedsParent(ctx, &bob)) {
		t.Error("self-declared 12")
	}
	must(m.Assure(ctx, bob, 40, minors.VerifiableCredential, ""))
	if !must(m.IsVerifiedAdult(ctx, &bob)) || !must(m.Allows(ctx, &bob, state("MD"))) {
		t.Error("verified adult")
	}
	client.Get("/adults").AssertStatus(403)
}

func TestUnknownAgeCountsAsUnder13WhenConfigured(t *testing.T) {
	_, ctx, m := newApp(t, "true")
	ana := privacy.NewSubject("User", 1)
	if !must(m.NeedsParent(ctx, &ana)) || must(m.Allows(ctx, &ana, nil)) || must(m.Allows(ctx, nil, nil)) {
		t.Error("unknown = under 13")
	}
}

func TestOwnConsentStopsCountingUnder13(t *testing.T) {
	_, ctx, m := newApp(t, "false")
	teen := privacy.NewSubject("User", 1)
	must(m.Assure(ctx, teen, 14, minors.SelfDeclaration, ""))
	must(m.OptIn(ctx, teen, nil))
	if !must(m.HasOptedIn(ctx, teen)) {
		t.Error("14 consents")
	}
	must(m.Assure(ctx, teen, 12, minors.Document, ""))
	if must(m.HasOptedIn(ctx, teen)) {
		t.Error("now known to be under 13")
	}
}
