package genericargs

import (
	"time"

	"example.test/embedded"
)

func query() {
	PostFields.Value.Ge(10)
	PostFields.Items.Eq([]time.Time{})
	PostFields.Extra.Ge(10)
	PostFields.Bytes.Eq([localArrayLength + embedded.ArrayLength + len("x")]byte{})
	PostFields.Secret.Eq(Post{}.Secret)
	PostFields.NestedSecret.Eq(Post{}.NestedSecret)
	PostFields.DetailsSecretNamed.Eq(Post{}.NamedPrivate.Details.SecretNamed)
	PostFields.PrivateSecret.Eq(Post{}.Private.Secret)
	PostFields.Details.Eq(struct {
		Label    string
		When     time.Time
		Count    Score
		private  bool
		Run      func(Score) time.Time
		Incoming chan<- Score
		Handler  interface {
			Handle(Score) time.Time
			private()
		}
		Nested struct {
			hidden int
			Stamp  time.Time
		} `json:"nested"`
	}{})
	PostFields.Count.Ge(10)
}
