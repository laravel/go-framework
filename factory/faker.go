package factory

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/hash"
	"go.laravel.com/internal/scope"
	"go.laravel.com/numeric"
)

type fakerKey struct{}

// WithFaker returns a copy of ctx whose factories make their values with
// fake.
func WithFaker(ctx context.Context, fake *Faker) context.Context {
	return context.WithValue(ctx, fakerKey{}, fake)
}

// FakerOf returns the faker that ctx carries, which factories make their
// values with, or a new one that hashes passwords with the rounds of ctx's
// application, when it has one.
func FakerOf(ctx context.Context) *Faker {
	if fake, ok := ctx.Value(fakerKey{}).(*Faker); ok {
		return fake
	}
	fake := &Faker{}
	if app, ok := scope.Find[interface{ Config() *config.Config }](ctx); ok {
		fake.Hasher = hash.Hasher{Rounds: app.Config().Hashing.Rounds}
		fake.Clock = func() time.Time { return scope.Now(ctx) }
	}

	return fake
}

// A Faker makes random values that look like real data, such as names,
// email addresses, and text, for a factory's definition and states. Its
// methods are safe to call from several goroutines.
//
// Its zero value works. Factories take theirs from the context, which
// [WithFaker] gives one: db:seed gives each run one, and laraveltest gives
// each test's contexts the test's faker. Without one, a factory makes a
// faker for the call. The faker's Hasher is the application's, so
// [Faker.Password] uses the rounds that BCRYPT_ROUNDS sets.
type Faker struct {
	// Hasher hashes [Faker.Password]'s password. Its zero value uses 12
	// rounds.
	Hasher hash.Hasher
	// Seed starts the faker's random values, so that a faker with the same
	// seed makes the same values in the same order. Zero means a random
	// seed. laraveltest seeds each test's faker from the test's name, so a
	// test that fails gets the same values when it runs again.
	Seed uint64
	// Clock returns the time that [Faker.Now] returns, and that
	// [Faker.Past] and [Faker.Future] count from. Nil means time.Now. The
	// faker that FakerOf and laraveltest give you reads the application's
	// clock, so a test that travels in time moves these values too.
	Clock func() time.Time

	// once makes source, which fakers from With share.
	once   sync.Once
	source *source

	mu       sync.Mutex
	password string
}

// A source is the random values of a faker, and the values that its Unique
// gave out, by the method that made them.
type source struct {
	mu     sync.Mutex
	rand   *rand.Rand
	unique map[string]map[string]bool
}

// With returns a faker that draws from f's random values and remembers the
// values that f's Unique gave out, so the two never give out the same
// unique value, but reads its time from clock and hashes its password with
// hasher. A test that runs two applications gives each one a faker from
// one seeded faker this way:
//
//	fake := base.With(func() time.Time { return date.Now(ctx) }, hash.Hasher{Rounds: 4})
//
// The new faker's Seed is f's.
func (f *Faker) With(clock func() time.Time, hasher hash.Hasher) *Faker {
	return &Faker{Hasher: hasher, Seed: f.Seed, Clock: clock, source: f.shared()}
}

// shared returns the faker's source, made from its Seed on first use.
func (f *Faker) shared() *source {
	f.once.Do(func() {
		if f.source != nil {
			return
		}
		seed := f.Seed
		if seed == 0 {
			seed = rand.Uint64()
		}
		f.source = &source{rand: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
	})

	return f.source
}

// draw calls value with the faker's random values, while it holds their
// lock.
func draw[T any](f *Faker, value func(r *rand.Rand) T) T {
	s := f.shared()
	s.mu.Lock()
	defer s.mu.Unlock()

	return value(s.rand)
}

func pick[T any](r *rand.Rand, items []T) T {
	return items[r.IntN(len(items))]
}

// Name returns a person's full name, such as Ayla Hirthe.
func (f *Faker) Name() string {
	return draw(f, func(r *rand.Rand) string { return pick(r, firstNames) + " " + pick(r, lastNames) })
}

// FirstName returns a first name.
func (f *Faker) FirstName() string {
	return draw(f, func(r *rand.Rand) string { return pick(r, firstNames) })
}

// LastName returns a last name.
func (f *Faker) LastName() string {
	return draw(f, func(r *rand.Rand) string { return pick(r, lastNames) })
}

// UserName returns a user name, such as ayla.hirthe or ayla42.
func (f *Faker) UserName() string {
	return draw(f, func(r *rand.Rand) string {
		first := strings.ToLower(pick(r, firstNames))
		if r.IntN(2) == 0 {
			return first + "." + strings.ToLower(pick(r, lastNames))
		}

		return first + strconv.Itoa(r.IntN(100))
	})
}

// Email returns an address at example.com, example.org, or example.net,
// which are reserved, so mail sent to it goes nowhere.
func (f *Faker) Email() string {
	return draw(f, func(r *rand.Rand) string {
		return strings.ToLower(pick(r, firstNames)+"."+pick(r, lastNames)) + "@" + pick(r, emailDomains)
	})
}

// Word returns a lorem ipsum word.
func (f *Faker) Word() string {
	return draw(f, func(r *rand.Rand) string { return pick(r, words) })
}

// Words returns count lorem ipsum words, separated by spaces.
func (f *Faker) Words(count int) string {
	return draw(f, func(r *rand.Rand) string { return wordsOf(r, count) })
}

func wordsOf(r *rand.Rand, count int) string {
	picked := make([]string, count)
	for i := range picked {
		picked[i] = pick(r, words)
	}

	return strings.Join(picked, " ")
}

// Slug returns three lorem ipsum words joined by hyphens, such as
// dolor-sit-amet, for a column that a URL holds.
func (f *Faker) Slug() string {
	return draw(f, func(r *rand.Rand) string { return strings.ReplaceAll(wordsOf(r, 3), " ", "-") })
}

// Sentence returns a lorem ipsum sentence of four to ten words.
func (f *Faker) Sentence() string {
	return draw(f, sentence)
}

func sentence(r *rand.Rand) string {
	text := wordsOf(r, 4+r.IntN(7))

	return strings.ToUpper(text[:1]) + text[1:] + "."
}

// Paragraph returns a lorem ipsum paragraph of three to six sentences.
func (f *Faker) Paragraph() string {
	return draw(f, paragraph)
}

func paragraph(r *rand.Rand) string {
	sentences := make([]string, 3+r.IntN(4))
	for i := range sentences {
		sentences[i] = sentence(r)
	}

	return strings.Join(sentences, " ")
}

// Paragraphs returns count paragraphs, separated by blank lines.
func (f *Faker) Paragraphs(count int) string {
	return draw(f, func(r *rand.Rand) string {
		paragraphs := make([]string, count)
		for i := range paragraphs {
			paragraphs[i] = paragraph(r)
		}

		return strings.Join(paragraphs, "\n\n")
	})
}

// Number returns a whole number from low to high, including both.
func (f *Faker) Number(low, high int) int {
	return draw(f, func(r *rand.Rand) int { return low + r.IntN(high-low+1) })
}

// Decimal returns a number from low to high, including both, with scale
// digits after its point, such as a price from Decimal(1, 999, 2).
func (f *Faker) Decimal(low, high int64, scale int) numeric.Decimal {
	factor := int64(math.Pow10(scale))

	return draw(f, func(r *rand.Rand) numeric.Decimal {
		return numeric.New(low*factor+r.Int64N((high-low)*factor+1), int32(scale))
	})
}

// Float returns a number from low to high, such as a rating from
// Float(0, 5).
func (f *Faker) Float(low, high float64) float64 {
	return draw(f, func(r *rand.Rand) float64 { return low + r.Float64()*(high-low) })
}

// Boolean returns true percent percent of the time, so Boolean(25) is true
// about once in four calls.
func (f *Faker) Boolean(percent int) bool {
	return draw(f, func(r *rand.Rand) bool { return r.IntN(100) < percent })
}

// Pick returns one of items.
func (f *Faker) Pick[T any](items ...T) T {
	return draw(f, func(r *rand.Rand) T { return pick(r, items) })
}

// Past returns a time within d before [Faker.Now], to the second.
func (f *Faker) Past(d time.Duration) time.Time {
	now := f.Now()

	return draw(f, func(r *rand.Rand) time.Time { return now.Add(-randomSpan(r, d)) })
}

// Future returns a time within d after [Faker.Now], to the second.
func (f *Faker) Future(d time.Duration) time.Time {
	now := f.Now()

	return draw(f, func(r *rand.Rand) time.Time { return now.Add(randomSpan(r, d)) })
}

// Between returns a time from start to end, including both, to the second,
// such as a date in last year's season.
func (f *Faker) Between(start, end time.Time) time.Time {
	return draw(f, func(r *rand.Rand) time.Time {
		return time.Unix(start.Unix()+r.Int64N(end.Unix()-start.Unix()+1), 0).In(start.Location())
	})
}

// Now returns the current time on the faker's clock, for a definition's
// timestamps, such as a user whose email is already verified:
//
//	EmailVerifiedAt: new(fake.Now()),
//
// In a test, it's the application's time, so it moves when the test
// travels.
func (f *Faker) Now() time.Time {
	if f.Clock == nil {
		return time.Now()
	}

	return f.Clock()
}

// randomSpan returns a whole number of seconds from one to d.
func randomSpan(r *rand.Rand, d time.Duration) time.Duration {
	return time.Duration(1+r.Int64N(max(int64(d/time.Second), 1))) * time.Second
}

// Company returns a company's name, such as Hirthe Group.
func (f *Faker) Company() string {
	return draw(f, func(r *rand.Rand) string { return pick(r, lastNames) + " " + pick(r, companySuffixes) })
}

// City returns a city's name.
func (f *Faker) City() string {
	return draw(f, func(r *rand.Rand) string { return pick(r, cities) })
}

// State returns the name of a US state, such as Texas.
func (f *Faker) State() string {
	return draw(f, func(r *rand.Rand) string { return pick(r, states) })
}

// PostalCode returns a five-digit postal code, such as 04102.
func (f *Faker) PostalCode() string {
	return draw(f, func(r *rand.Rand) string { return fmt.Sprintf("%05d", 501+r.IntN(99000)) })
}

// Country returns a country's name, such as Portugal.
func (f *Faker) Country() string {
	return draw(f, func(r *rand.Rand) string { return pick(r, countries).name })
}

// CountryCode returns a country's two-letter ISO 3166 code, such as PT.
func (f *Faker) CountryCode() string {
	return draw(f, func(r *rand.Rand) string { return pick(r, countries).code })
}

// StreetAddress returns a street address, such as 4120 Maple Avenue.
func (f *Faker) StreetAddress() string {
	return draw(f, func(r *rand.Rand) string {
		return fmt.Sprintf("%d %s %s", 1+r.IntN(9999), pick(r, streetNames), pick(r, streetSuffixes))
	})
}

// PhoneNumber returns a phone number in the 555 range, which is reserved
// for fiction, such as (412) 555-0187.
func (f *Faker) PhoneNumber() string {
	return draw(f, func(r *rand.Rand) string {
		return fmt.Sprintf("(%d) 555-%04d", 201+r.IntN(780), 100+r.IntN(100))
	})
}

// URL returns a website's address at one of the reserved example domains.
func (f *Faker) URL() string {
	return draw(f, func(r *rand.Rand) string {
		return "https://" + pick(r, words) + "." + pick(r, emailDomains)
	})
}

// IPv4 returns an IPv4 address in a range reserved for documentation, such
// as 198.51.100.24, so it never names a real host.
func (f *Faker) IPv4() string {
	return draw(f, func(r *rand.Rand) string {
		return pick(r, []string{"192.0.2", "198.51.100", "203.0.113"}) + "." + strconv.Itoa(1+r.IntN(254))
	})
}

// IPv6 returns an IPv6 address in 2001:db8::/32, the range reserved for
// documentation, such as 2001:db8:85a3:8d3:1319:8a2e:370:7348.
func (f *Faker) IPv6() string {
	return draw(f, func(r *rand.Rand) string {
		groups := []string{"2001", "db8"}
		for range 6 {
			groups = append(groups, strconv.FormatUint(r.Uint64N(1<<16), 16))
		}

		return strings.Join(groups, ":")
	})
}

// UUID returns a random version 4 UUID, such as
// 1b9d6bcd-bbfd-4b2d-9b5d-ab8dfbbd4bed.
func (f *Faker) UUID() string {
	return draw(f, func(r *rand.Rand) string {
		var b [16]byte
		for i := range b {
			b[i] = byte(r.UintN(256))
		}
		b[6] = b[6]&0x0f | 0x40
		b[8] = b[8]&0x3f | 0x80

		return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
	})
}

// ULID returns a random ULID whose time is [Faker.Now], such as
// 01JD4V9Q8Y6X0F3W2K7RNC5MZB.
func (f *Faker) ULID() string {
	ms := uint64(f.Now().UnixMilli())

	return draw(f, func(r *rand.Rand) string {
		hi, lo := ms<<16|r.Uint64N(1<<16), r.Uint64()
		var b [26]byte
		for i := len(b) - 1; i >= 0; i-- {
			b[i] = crockford[lo&31]
			lo = lo>>5 | hi<<59
			hi >>= 5
		}

		return string(b[:])
	})
}

// crockford is the alphabet of Crockford's base32, which a ULID is written
// in.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

const alphanumerics = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// Alphanumeric returns length random letters and digits.
func (f *Faker) Alphanumeric(length int) string {
	return draw(f, func(r *rand.Rand) string {
		b := make([]byte, length)
		for i := range b {
			b[i] = alphanumerics[r.IntN(len(alphanumerics))]
		}

		return string(b)
	})
}

// Password returns the hash of "password", which a factory sets on a user
// so a test can log in as them. The faker hashes it once, with its Hasher,
// and returns the same hash every time after, so creating many users costs
// one hash.
//
// It panics when the hasher can't hash, which only rounds outside
// [hash.MinRounds] and [hash.MaxRounds] cause.
func (f *Faker) Password() string {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.password == "" {
		hashed, err := f.Hasher.Make("password")
		if err != nil {
			panic("factory: the faker's hasher can't hash a password: " + err.Error())
		}
		f.password = hashed
	}

	return f.password
}

// Unique returns a faker whose values don't repeat, for columns with a
// unique index:
//
//	Email: fake.Unique().Email(),
//
// It knows the values that this faker's Unique gave out, and the Unique of
// each faker that shares its values through [Faker.With], not the rows in
// the table.
func (f *Faker) Unique() Unique {
	return Unique{f}
}

// Unique makes values that its [Faker] hasn't given out from the same
// method before. When ten values in a row repeat, it adds a number to the
// next one, as in ayla.hirthe.2@example.net, so it doesn't run out.
type Unique struct {
	f *Faker
}

// draws is how many repeated values Unique draws before it adds a number.
const draws = 10

// Name returns a full name that Unique hasn't given out.
func (u Unique) Name() string {
	return u.text("name", u.f.Name, func(name string, n int) string { return fmt.Sprintf("%s %d", name, n) })
}

// FirstName returns a first name that Unique hasn't given out.
func (u Unique) FirstName() string {
	return u.text("first_name", u.f.FirstName, func(name string, n int) string { return fmt.Sprintf("%s %d", name, n) })
}

// LastName returns a last name that Unique hasn't given out.
func (u Unique) LastName() string {
	return u.text("last_name", u.f.LastName, func(name string, n int) string { return fmt.Sprintf("%s %d", name, n) })
}

// UserName returns a user name that Unique hasn't given out.
func (u Unique) UserName() string {
	return u.text("user_name", u.f.UserName, func(name string, n int) string { return fmt.Sprintf("%s%d", name, n) })
}

// Email returns an email address that Unique hasn't given out.
func (u Unique) Email() string {
	return u.text("email", u.f.Email, func(email string, n int) string {
		local, domain, _ := strings.Cut(email, "@")

		return fmt.Sprintf("%s.%d@%s", local, n, domain)
	})
}

// Word returns a word that Unique hasn't given out.
func (u Unique) Word() string {
	return u.text("word", u.f.Word, func(word string, n int) string { return fmt.Sprintf("%s%d", word, n) })
}

// Slug returns a slug that Unique hasn't given out, such as
// dolor-sit-amet-2.
func (u Unique) Slug() string {
	return u.text("slug", u.f.Slug, func(slug string, n int) string { return fmt.Sprintf("%s-%d", slug, n) })
}

// Company returns a company's name that Unique hasn't given out.
func (u Unique) Company() string {
	return u.text("company", u.f.Company, func(name string, n int) string { return fmt.Sprintf("%s %d", name, n) })
}

// PhoneNumber returns a phone number that Unique hasn't given out, such as
// (412) 555-0187 x2.
func (u Unique) PhoneNumber() string {
	return u.text("phone_number", u.f.PhoneNumber, func(phone string, n int) string { return fmt.Sprintf("%s x%d", phone, n) })
}

// URL returns a website's address that Unique hasn't given out.
func (u Unique) URL() string {
	return u.text("url", u.f.URL, func(url string, n int) string { return fmt.Sprintf("%s/%d", url, n) })
}

// Alphanumeric returns length letters and digits that Unique hasn't given
// out. A number would change the length, so it panics once a thousand draws
// in a row repeat, such as after it gave out most of the 62 strings of
// length 1.
func (u Unique) Alphanumeric(length int) string {
	for range 1000 {
		if text := u.f.Alphanumeric(length); u.claim("alphanumeric", text) {
			return text
		}
	}

	panic(fmt.Sprintf("factory: Unique().Alphanumeric(%d) gave out nearly every string of %[1]d characters", length))
}

// Number returns a whole number from low to high that Unique hasn't given
// out. It panics once it has given out every number in the range.
func (u Unique) Number(low, high int) int {
	for range draws {
		n := u.f.Number(low, high)
		if u.claim("number", strconv.Itoa(n)) {
			return n
		}
	}
	for n := low; n <= high; n++ {
		if u.claim("number", strconv.Itoa(n)) {
			return n
		}
	}

	panic(fmt.Sprintf("factory: Unique().Number gave out every number from %d to %d", low, high))
}

// text returns a value of next that method hasn't given out. After draws
// repeats, vary adds a number to a value until it's new.
func (u Unique) text(method string, next func() string, vary func(value string, n int) string) string {
	for range draws {
		if value := next(); u.claim(method, value) {
			return value
		}
	}
	value := next()
	for n := 2; ; n++ {
		if varied := vary(value, n); u.claim(method, varied) {
			return varied
		}
	}
}

// claim records value for method, and reports whether it's new.
func (u Unique) claim(method, value string) bool {
	s := u.f.shared()
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.unique == nil {
		s.unique = map[string]map[string]bool{}
	}
	given := s.unique[method]
	if given == nil {
		given = map[string]bool{}
		s.unique[method] = given
	}
	if given[value] {
		return false
	}
	given[value] = true

	return true
}
