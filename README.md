![Laravel Go US Privacy Minors](banners/laravel-go-us-privacy-minors.png)

# Laravel Go US Privacy Minors

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-us-privacy-minors?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-us-privacy-minors/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-us-privacy-minors/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-us-privacy-minors/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-us-privacy-minors?style=flat-square)](LICENSE.md)

Minors under the US state privacy laws for [Laravel for Go](https://go.laravel.com): keep the age from age checks that expire (never the document or birth date), no targeted advertising or sale of a known minor's data (under the state's minor age, 13 to 18) without consent (from the minor at 13 or over, from a verified parent or guardian under 13, COPPA), never under 18 in Maryland, optionally treat users with no age result as under 13, and guard routes with `EnsureVerifiedAdult`. The minor age and rule of each state come from [laravel-go-us-privacy](https://github.com/jeffersongoncalves/laravel-go-us-privacy).

Go port of [jeffersongoncalves/laravel-us-privacy-minors](https://github.com/jeffersongoncalves/laravel-us-privacy-minors).

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-us-privacy-minors
```

Register it next to `usprivacy.New`. It adds the `us_privacy_age_assurances`, `us_privacy_guardian_links` and `us_privacy_minor_opt_ins` migrations and `us-privacy:minors`.

```go
import (
	usprivacy "github.com/jeffersongoncalves/laravel-go-us-privacy"
	minors "github.com/jeffersongoncalves/laravel-go-us-privacy-minors"
)

laravel.Options{
	Packages: []laravel.Package{usprivacy.New(), minors.New()},
	Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
		route.Get("/adults", adults).Middleware(minors.EnsureVerifiedAdult{})
	}},
}
```

| Env | Default | |
|---|---|---|
| `US_PRIVACY_MINORS_TREAT_UNKNOWN_AS_MINOR` | `false` | Treat users with no age result as under 13 (a service directed to children) |
| `US_PRIVACY_MINORS_VERIFY_URL` | (none) | Where `EnsureVerifiedAdult` sends users; none = 403 |

## Usage

```go
m := minors.From(ctx)
m.Assure(ctx, ana, 16, minors.OSSignal, "")   // the age, never the document
m.Age(ctx, &ana)                              // 16, true: reliable results win, the youngest counts
m.IsMinorUnder(ctx, &ana, &rules)             // under the state's minor age
m.NeedsParent(ctx, &ana)                      // under 13 (COPPA)

link, _ := minors.Link(ctx, kid, dad, "father", true)
m.OptIn(ctx, kid, &link)                      // under 13: a verified parent's link
m.OptIn(ctx, ana, nil)                        // 13 or over: the minor
minors.RevokeOptIn(ctx, ana)

m.Allows(ctx, &ana, &rules)                   // targeted advertising / sale, as far as age goes
m.WithoutOptIn(ctx, &rules)                   // known minors without consent
```

```bash
go run . us-privacy:minors --state=CO [--json]
```

Errors come back as `error` (`ErrInvalidAge`, `ErrNeedsParent`, query errors). Combine `Allows` with [laravel-go-us-privacy-opt-out](https://github.com/jeffersongoncalves/laravel-go-us-privacy-opt-out).

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
