// Package usprivacyminors is minors under the US state privacy laws for Laravel for Go: keep the
// age from age checks that expire (never the document or birth date), no targeted advertising or
// sale of a known minor's data (under the state's minor age, 13 to 18) without consent (from the
// minor at 13 or over, from a verified parent or guardian under 13, COPPA), never under 18 in
// Maryland, optionally treat users with no age result as under 13, and guard routes with
// EnsureVerifiedAdult.
package usprivacyminors

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"slices"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/console"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/schema"
	"go.laravel.com/web"

	"github.com/jeffersongoncalves/laravel-go-privacy"
	usprivacy "github.com/jeffersongoncalves/laravel-go-us-privacy"
)

// AssuranceMethod is how an age was checked.
type AssuranceMethod string

const (
	// SelfDeclaration is never a reliable age check.
	SelfDeclaration AssuranceMethod = "self_declaration"
	// OSSignal is the operating system's age signal.
	OSSignal AssuranceMethod = "os_signal"
	// StoreSignal is the app store's age signal.
	StoreSignal          AssuranceMethod = "store_signal"
	Document             AssuranceMethod = "document"
	FacialEstimation     AssuranceMethod = "facial_estimation"
	VerifiableCredential AssuranceMethod = "verifiable_credential"
	// Guardian is the age stated by a linked, verified guardian.
	Guardian AssuranceMethod = "guardian"
)

// Config is the package config.
type Config struct {
	// ParentAge: below it, the consent must come from a parent or guardian (COPPA). Default 13.
	// The age below which consent is needed at all comes from each state's law (MinorAge).
	ParentAge int
	// ReliableMethods count as reliable age checks. Never self-declaration.
	ReliableMethods []AssuranceMethod
	// ValidFor is how long a result stays valid, per method (missing or zero = forever).
	ValidFor map[AssuranceMethod]privacy.Period
	// TreatUnknownAsMinor (US_PRIVACY_MINORS_TREAT_UNKNOWN_AS_MINOR, default false): most laws
	// apply when you know the age, or wilfully disregard it. Turn it on to treat users with no age
	// result as under 13, e.g. for a service directed to children.
	TreatUnknownAsMinor bool
	// VerifyURL (US_PRIVACY_MINORS_VERIFY_URL) is where EnsureVerifiedAdult sends users; empty =
	// 403.
	VerifyURL string
	// UserKind is the privacy.Subject kind of the logged-in user (auth.ID); default User.
	UserKind string
}

// DefaultConfig is COPPA's 13 and results valid for a year (30 days for device signals).
func DefaultConfig() Config {
	return Config{
		ParentAge:       13,
		ReliableMethods: []AssuranceMethod{OSSignal, StoreSignal, Document, FacialEstimation, VerifiableCredential},
		ValidFor: map[AssuranceMethod]privacy.Period{
			SelfDeclaration: privacy.Years(1), OSSignal: privacy.Days(30), StoreSignal: privacy.Days(30),
			Document: privacy.Years(1), FacialEstimation: privacy.Years(1), VerifiableCredential: privacy.Years(1),
			Guardian: privacy.Years(1),
		},
		UserKind: "User",
	}
}

// Package registers the migration and us-privacy:minors. Register usprivacy.New too.
type Package struct {
	configure []func(cfg *Config)
	config    Config
}

// New returns the package. configure runs after the env vars.
func New(configure ...func(cfg *Config)) *Package {
	p := &Package{configure: configure, config: DefaultConfig()}
	for _, c := range configure {
		c(&p.config)
	}
	return p
}

// Register reads US_PRIVACY_MINORS_*, adds the migration, the command and the service.
func (p *Package) Register(app *laravel.Registrar) error {
	cfg := DefaultConfig()
	cfg.TreatUnknownAsMinor = app.Env().Bool("US_PRIVACY_MINORS_TREAT_UNKNOWN_AS_MINOR", false)
	cfg.VerifyURL = app.Env().String("US_PRIVACY_MINORS_VERIFY_URL", "")
	for _, c := range p.configure {
		c(&cfg)
	}
	p.config = cfg
	app.Services(p)
	app.Migrations(Migrations...)
	app.Commands(&MinorsCommand{})
	return nil
}

// From resolves the registered service.
func From(ctx context.Context) *Package { return laravel.ServicesOf[*Package](ctx) }

func now(ctx context.Context) time.Time { return date.Now(ctx).UTC() }

// AgeAssurance is one age check: the age at AssuredAt, never what was used to reach it (data
// minimization).
type AgeAssurance struct {
	ID          int64
	SubjectType string
	SubjectID   string
	Age         int
	Method      AssuranceMethod
	Provider    *string
	AssuredAt   time.Time
	ExpiresAt   *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (AgeAssurance) TableName() string { return "us_privacy_age_assurances" }

// CurrentAge is the checked age plus the whole years since the check (a lower bound) at at.
func (a AgeAssurance) CurrentAge(at time.Time) int {
	years := at.Year() - a.AssuredAt.Year()
	if at.Month() < a.AssuredAt.Month() || (at.Month() == a.AssuredAt.Month() && at.Day() < a.AssuredAt.Day()) {
		years--
	}
	return a.Age + max(years, 0)
}

func (a AgeAssurance) valid(at time.Time) bool { return a.ExpiresAt == nil || a.ExpiresAt.After(at) }

// GuardianLink links a minor's account to a parent or guardian, who consents for consumers under
// 13 (COPPA). Only a verified, unrevoked link counts.
type GuardianLink struct {
	ID           int64
	MinorType    string
	MinorID      string
	GuardianType string
	GuardianID   string
	Relationship *string
	VerifiedAt   *time.Time
	RevokedAt    *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (GuardianLink) TableName() string { return "us_privacy_guardian_links" }

func (l GuardianLink) IsActive() bool { return l.VerifiedAt != nil && l.RevokedAt == nil }

// VerifyLink marks the link as verified with reasonable efforts.
func VerifyLink(ctx context.Context, l *GuardianLink) error {
	return model.Update(ctx, l, db.Values{"verified_at": now(ctx)})
}

// RevokeLink revokes the link.
func RevokeLink(ctx context.Context, l *GuardianLink) error {
	return model.Update(ctx, l, db.Values{"revoked_at": now(ctx)})
}

// OptIn is the consent to targeted advertising and sale of the personal data of a known minor
// (under the state's minor age): from the minor at 13 or over, from a parent or guardian under 13.
type OptIn struct {
	ID          int64
	SubjectType string
	SubjectID   string
	// GuardianLinkID is nil when the minor consented; the guardian link when a parent did.
	GuardianLinkID *int64
	OptedInAt      time.Time
	RevokedAt      *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (OptIn) TableName() string { return "us_privacy_minor_opt_ins" }

func (o OptIn) ByParent() bool { return o.GuardianLinkID != nil }

// ErrInvalidAge is returned for an age outside 0..130.
var ErrInvalidAge = errors.New("usprivacyminors: invalid age")

// ErrNeedsParent is returned when a consumer under 13 opts in without a verified parent.
var ErrNeedsParent = errors.New("usprivacyminors: consumers under 13 need the consent of a verified parent or guardian (COPPA)")

// Assure records the result of an age check. Pass the age, never the document; provider may be
// empty.
func (p *Package) Assure(ctx context.Context, subject privacy.Subject, age int, method AssuranceMethod, provider string) (AgeAssurance, error) {
	if age < 0 || age > 130 {
		return AgeAssurance{}, fmt.Errorf("%w [%d]", ErrInvalidAge, age)
	}
	at := now(ctx)
	a := AgeAssurance{SubjectType: subject.Kind, SubjectID: subject.ID, Age: age, Method: method, AssuredAt: at}
	if provider != "" {
		a.Provider = &provider
	}
	if period := p.config.ValidFor[method]; !period.IsZero() {
		expires := at.AddDate(period.Years, period.Months, period.Days)
		a.ExpiresAt = &expires
	}
	err := model.Create(ctx, &a)
	return a, err
}

// decide returns the subject's age, whether it is known and whether a reliable method backs it.
// Reliable results outweigh self-declaration; among the counted results, the youngest wins (the
// most protective reading).
func (p *Package) decide(ctx context.Context, subject *privacy.Subject) (age int, known, reliable bool, err error) {
	if subject == nil {
		return 0, false, false, nil
	}
	all, err := model.Query[AgeAssurance]().WhereEq("subject_type", subject.Kind).WhereEq("subject_id", subject.ID).Get(ctx)
	if err != nil {
		return 0, false, false, err
	}
	at := now(ctx)
	var valid, trusted []AgeAssurance
	for _, a := range all {
		if !a.valid(at) {
			continue
		}
		valid = append(valid, a)
		if slices.Contains(p.config.ReliableMethods, a.Method) {
			trusted = append(trusted, a)
		}
	}
	counted := valid
	if trusted != nil {
		counted = trusted
	}
	for i, a := range counted {
		if i == 0 || a.CurrentAge(at) < age {
			age = a.CurrentAge(at)
		}
	}
	return age, len(counted) > 0, trusted != nil, nil
}

// Age is the subject's current age; false when unknown (or nil).
func (p *Package) Age(ctx context.Context, subject *privacy.Subject) (int, bool, error) {
	age, known, _, err := p.decide(ctx, subject)
	return age, known, err
}

// IsVerifiedAdult reports that a reliable method says 18 or more.
func (p *Package) IsVerifiedAdult(ctx context.Context, subject *privacy.Subject) (bool, error) {
	age, known, reliable, err := p.decide(ctx, subject)
	return known && reliable && age >= 18, err
}

func (p *Package) below(ctx context.Context, subject *privacy.Subject, limit int) (bool, error) {
	age, known, err := p.Age(ctx, subject)
	if !known {
		return p.config.TreatUnknownAsMinor, err
	}
	return age < limit, err
}

// IsMinorUnder reports a subject known to be under the minor age of rules (13, 16, 17 or 18), or
// unknown when TreatUnknownAsMinor is on. Without a state law (nil) only the COPPA age counts.
func (p *Package) IsMinorUnder(ctx context.Context, subject *privacy.Subject, rules *usprivacy.StateRules) (bool, error) {
	limit := p.config.ParentAge
	if rules != nil {
		limit = max(rules.MinorAge, limit)
	}
	return p.below(ctx, subject, limit)
}

// NeedsParent reports a subject under 13: only a parent or guardian can consent (COPPA, and
// every state law).
func (p *Package) NeedsParent(ctx context.Context, subject *privacy.Subject) (bool, error) {
	return p.below(ctx, subject, p.config.ParentAge)
}

func activeLinks(minor privacy.Subject) *model.Builder[GuardianLink] {
	return model.Query[GuardianLink]().WhereEq("minor_type", minor.Kind).WhereEq("minor_id", minor.ID).
		WhereNotNull("verified_at").WhereNull("revoked_at")
}

// HasGuardian reports an active guardian link.
func HasGuardian(ctx context.Context, minor privacy.Subject) (bool, error) {
	return activeLinks(minor).Exists(ctx)
}

// Link links a minor to their parent or guardian. Only a verified link counts (or call
// VerifyLink once checked).
func Link(ctx context.Context, minor, guardian privacy.Subject, relationship string, verified bool) (GuardianLink, error) {
	l := GuardianLink{MinorType: minor.Kind, MinorID: minor.ID, GuardianType: guardian.Kind, GuardianID: guardian.ID}
	if relationship != "" {
		l.Relationship = &relationship
	}
	if verified {
		at := now(ctx)
		l.VerifiedAt = &at
	}
	err := model.Create(ctx, &l)
	return l, err
}

// Guardians returns the minor's active guardians.
func Guardians(ctx context.Context, minor privacy.Subject) ([]privacy.Subject, error) {
	links, err := activeLinks(minor).Get(ctx)
	guardians := make([]privacy.Subject, len(links))
	for i, l := range links {
		guardians[i] = privacy.Subject{Kind: l.GuardianType, ID: l.GuardianID}
	}
	return guardians, err
}

// OptIn records the consent to targeted advertising and sale for a known minor. From 13 the minor
// consents (parent nil); under 13 pass the verified guardian link of the parent who authorizes it,
// or get ErrNeedsParent.
func (p *Package) OptIn(ctx context.Context, subject privacy.Subject, parent *GuardianLink) (OptIn, error) {
	needs, err := p.NeedsParent(ctx, &subject)
	if err != nil {
		return OptIn{}, err
	}
	if needs && (parent == nil || !parent.IsActive() || parent.MinorType != subject.Kind || parent.MinorID != subject.ID) {
		return OptIn{}, ErrNeedsParent
	}
	o := OptIn{SubjectType: subject.Kind, SubjectID: subject.ID, OptedInAt: now(ctx)}
	if parent != nil {
		o.GuardianLinkID = &parent.ID
	}
	err = model.Create(ctx, &o)
	return o, err
}

func activeOptIns(subject privacy.Subject) *model.Builder[OptIn] {
	return model.Query[OptIn]().WhereEq("subject_type", subject.Kind).WhereEq("subject_id", subject.ID).WhereNull("revoked_at")
}

// RevokeOptIn withdraws the consent (the minor or the parent).
func RevokeOptIn(ctx context.Context, subject privacy.Subject) error {
	opts, err := activeOptIns(subject).Get(ctx)
	for i := range opts {
		if err == nil {
			err = model.Update(ctx, &opts[i], db.Values{"revoked_at": now(ctx)})
		}
	}
	return err
}

// HasOptedIn reports a valid consent. A consumer's own consent no longer counts if they turn out
// to be under 13.
func (p *Package) HasOptedIn(ctx context.Context, subject privacy.Subject) (bool, error) {
	latest, err := activeOptIns(subject).OrderByDesc("id").First(ctx)
	if db.IsNotFound(err) {
		return false, nil
	}
	if err != nil || latest.ByParent() {
		return err == nil, err
	}
	needs, err := p.NeedsParent(ctx, &subject)
	return !needs, err
}

// Allows reports whether you may use this consumer's data for targeted advertising or sell it, as
// far as their age goes under rules (their state's law; nil = none): at or over the state's minor
// age, or under it with consent; never under 18 in Maryland. Combine with
// laravel-go-us-privacy-opt-out.
func (p *Package) Allows(ctx context.Context, subject *privacy.Subject, rules *usprivacy.StateRules) (bool, error) {
	if subject == nil {
		return !p.config.TreatUnknownAsMinor, nil
	}
	minor, err := p.IsMinorUnder(ctx, subject, rules)
	if err != nil || !minor {
		return !minor, err
	}
	if rules != nil && rules.MinorRule == usprivacy.MinorProhibited {
		return false, nil
	}
	return p.HasOptedIn(ctx, *subject)
}

// WithoutOptIn lists the subjects known to be minors under rules without a valid consent: no
// targeted advertising or sale.
func (p *Package) WithoutOptIn(ctx context.Context, rules *usprivacy.StateRules) ([]privacy.Subject, error) {
	// ponytail: loads every result; paginate by subject if the table grows large.
	all, err := model.Query[AgeAssurance]().OrderBy("id").Get(ctx)
	if err != nil {
		return nil, err
	}
	at := now(ctx)
	var subjects []privacy.Subject
	for _, a := range all {
		s := privacy.Subject{Kind: a.SubjectType, ID: a.SubjectID}
		if a.valid(at) && !slices.Contains(subjects, s) {
			subjects = append(subjects, s)
		}
	}
	missing := []privacy.Subject{}
	for _, s := range subjects {
		minor, err := p.IsMinorUnder(ctx, &s, rules)
		if err != nil {
			return nil, err
		}
		if !minor {
			continue
		}
		consented, err := p.HasOptedIn(ctx, s)
		if err != nil {
			return nil, err
		}
		if !consented {
			missing = append(missing, s)
		}
	}
	return missing, nil
}

// EnsureVerifiedAdult lets only reliably verified adults through: the others go to
// US_PRIVACY_MINORS_VERIFY_URL, or get a 403.
type EnsureVerifiedAdult struct{}

func (EnsureVerifiedAdult) Handle(r *web.Request, next web.Next) *web.Response {
	p := From(r)
	var user *privacy.Subject
	if id := auth.ID(r); id != "" {
		user = &privacy.Subject{Kind: p.config.UserKind, ID: id}
	}
	adult, err := p.IsVerifiedAdult(r, user)
	if err != nil {
		return web.Fail(err)
	}
	if adult {
		return next(r)
	}
	if p.config.VerifyURL != "" && !r.WantsJSON() {
		return web.Redirect(p.config.VerifyURL)
	}
	return web.Abortf(http.StatusForbidden, "Age verification required.")
}

// MinorsCommand is us-privacy:minors [--state=XX] [--json]: users known to be minors without
// consent.
type MinorsCommand struct {
	state string
	json  bool
}

func (*MinorsCommand) Name() string { return "us-privacy:minors" }
func (*MinorsCommand) Description() string {
	return "List users known to be minors without consent: no targeted advertising or sale of their data"
}
func (c *MinorsCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&c.state, "state", "", "Two-letter state code (default: the strictest rules, minors under 18)")
	flags.BoolVar(&c.json, "json", false, "Print JSON")
}
func (c *MinorsCommand) Run(ctx context.Context, out *console.Console) error {
	p := From(ctx)
	var rules *usprivacy.StateRules
	if r, ok := usprivacy.From(ctx).RulesFor(c.state, now(ctx)); ok {
		rules = &r
	}
	subjects, err := p.WithoutOptIn(ctx, rules)
	if err != nil {
		return err
	}
	rows := []map[string]any{}
	for _, s := range subjects {
		age, _, err := p.Age(ctx, &s)
		if err != nil {
			return err
		}
		by := "minor"
		if rules != nil && rules.MinorRule == usprivacy.MinorProhibited {
			by = "none (prohibited)"
		} else if needs, err := p.NeedsParent(ctx, &s); err != nil {
			return err
		} else if needs {
			by = "parent"
		}
		rows = append(rows, map[string]any{"type": s.Kind, "id": s.ID, "age": age, "consent_by": by})
	}
	if c.json {
		b, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			return err
		}
		out.Line(string(b))
		return nil
	}
	law := "no state law"
	if rules != nil {
		law = rules.Name
	}
	out.Linef("%d minor(s) without consent under %s.", len(rows), law)
	for _, row := range rows {
		out.Linef("  %s#%s age %d consent by %s", row["type"], row["id"], row["age"], row["consent_by"])
	}
	return nil
}

// Migrations creates us_privacy_age_assurances, us_privacy_guardian_links and
// us_privacy_minor_opt_ins.
var Migrations = []db.Migration{{Name: "2026_12_07_995000_create_us_privacy_minors_tables", Run: func(ctx context.Context) error {
	return errors.Join(
		schema.Create(ctx, "us_privacy_age_assurances", func(t *schema.Blueprint) {
			t.ID()
			t.String("subject_type")
			t.String("subject_id")
			// The age at assured_at: never the document, selfie or birth date.
			t.Integer("age")
			t.String("method").Length(30)
			t.String("provider").Nullable()
			t.Timestamp("assured_at")
			t.Timestamp("expires_at").Nullable()
			t.Timestamps()
			t.Index("subject_type", "subject_id")
		}),
		schema.Create(ctx, "us_privacy_guardian_links", func(t *schema.Blueprint) {
			t.ID()
			t.String("minor_type")
			t.String("minor_id")
			t.String("guardian_type")
			t.String("guardian_id")
			t.String("relationship").Nullable()
			t.Timestamp("verified_at").Nullable()
			t.Timestamp("revoked_at").Nullable()
			t.Timestamps()
			t.Index("minor_type", "minor_id")
			t.Index("guardian_type", "guardian_id")
		}),
		schema.Create(ctx, "us_privacy_minor_opt_ins", func(t *schema.Blueprint) {
			t.ID()
			t.String("subject_type")
			t.String("subject_id")
			// Null when the minor (13 or over) consented; the guardian link when a parent did.
			t.BigInteger("guardian_link_id").Nullable()
			t.Timestamp("opted_in_at")
			t.Timestamp("revoked_at").Nullable()
			t.Timestamps()
			t.Index("subject_type", "subject_id")
		}),
	)
}}}
