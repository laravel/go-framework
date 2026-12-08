package factory_test

import (
	"fmt"
	"slices"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/factory"
	"go.laravel.com/model"
)

type Notable interface{ notable() }

func (*Post) notable() {}

type Video struct {
	ID   int64
	Name string

	Notes []Note `model:"morph_many,name=notable"`
	Tags  []Tag  `model:"morph_to_many,name=taggable,table=factorytest_taggables"`
}

func (Video) TableName() string { return "factorytest_videos" }

func (*Video) notable() {}

type Note struct {
	ID          int64
	Body        string
	NotableType string
	NotableID   int64

	Notable Notable `model:"morph_to"`
}

func (Note) TableName() string { return "factorytest_notes" }

var (
	videos = factory.New(func(fake *factory.Faker) Video {
		return Video{Name: fake.Sentence()}
	})
	notes = factory.New(func(fake *factory.Faker) Note {
		return Note{Body: fake.Sentence()}
	}).For("notable", posts)
)

// eachMorph runs test as each does, with tables for videos, notes, and
// the tags of videos, and with Post and Video as the connection's morphs.
func eachMorph(t *testing.T, test func(t *testing.T, conn *db.DB, fake *factory.Faker)) {
	each(t, func(t *testing.T, conn *db.DB, fake *factory.Faker) {
		ctx := factory.WithFaker(conn.Context(t.Context()), fake)
		schema := conn.Schema()
		for _, table := range []string{"factorytest_taggables", "factorytest_notes", "factorytest_videos"} {
			if err := schema.DropIfExists(ctx, table); err != nil {
				t.Fatal(err)
			}
		}
		for table, define := range map[string]func(table *db.Blueprint){
			"factorytest_videos":    func(table *db.Blueprint) { table.ID(); table.String("name") },
			"factorytest_notes":     func(table *db.Blueprint) { table.ID(); table.String("body"); table.Morphs("notable") },
			"factorytest_taggables": func(table *db.Blueprint) { table.ForeignID("tag_id"); table.Morphs("taggable") },
		} {
			if err := schema.Create(ctx, table, define); err != nil {
				t.Fatal(err)
			}
		}

		test(t, conn.WithMorphs(Post{}, Video{}), fake)
	})
}

// owner names the model a note holds, such as video 1.
func owner(n Notable) string {
	switch m := n.(type) {
	case *Post:
		return fmt.Sprintf("post %d", m.ID)
	case *Video:
		return fmt.Sprintf("video %d", m.ID)
	}

	return fmt.Sprintf("%T", n)
}

func TestForGivesAMorphToRelationshipItsParent(t *testing.T) {
	eachMorph(t, func(t *testing.T, conn *db.DB, fake *factory.Faker) {
		ctx := factory.WithFaker(conn.Context(t.Context()), fake)

		made, err := notes.For("notable", videos).CreateMany(ctx, 2)
		if err != nil {
			t.Fatal(err)
		}
		if made[0].NotableType != "video" || owner(made[0].Notable) != fmt.Sprintf("video %d", made[0].NotableID) || made[0].NotableID == made[1].NotableID {
			t.Errorf("the notes hold %s and %s, want a new video each", owner(made[0].Notable), owner(made[1].Notable))
		}
		if n := count(t, conn, "factorytest_posts"); n != 0 {
			t.Errorf("the definition's For created %d posts, want none once For gives the notes videos", n)
		}

		video, err := videos.Create(ctx)
		if err != nil {
			t.Fatal(err)
		}
		onVideo, err := notes.For("notable", &video).CreateMany(ctx, 2)
		if err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("video %d", video.ID)
		if owner(onVideo[0].Notable) != want || owner(onVideo[1].Notable) != want {
			t.Errorf("the notes hold %s and %s, want %s", owner(onVideo[0].Notable), owner(onVideo[1].Notable), want)
		}

		onPost, err := notes.Create(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if onPost.NotableType != "post" || owner(onPost.Notable) != fmt.Sprintf("post %d", onPost.NotableID) {
			t.Errorf("the definition's note holds %s with type %s, want its own post", owner(onPost.Notable), onPost.NotableType)
		}

		loose := notes.Make(factory.WithFaker(t.Context(), fake))
		if loose.Notable != nil || loose.NotableID != 0 {
			t.Errorf("Make gave the note %v, want no parent", loose.Notable)
		}

		if err := notes.For("notable", video).InsertMany(ctx, 3); err != nil {
			t.Fatal(err)
		}
		onVideoCount, err := model.Related[Note](&video, &video.Notes).Count(ctx)
		if err != nil || onVideoCount != 5 {
			t.Errorf("the video has %d notes (%v), want 5", onVideoCount, err)
		}
	})
}

func TestHasCreatesChildrenThroughPolymorphicRelationships(t *testing.T) {
	eachMorph(t, func(t *testing.T, conn *db.DB, fake *factory.Faker) {
		ctx := factory.WithFaker(conn.Context(t.Context()), fake)

		made, err := videos.Has("notes", 2, notes).Has("tags", 2, tags).CreateMany(ctx, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, video := range made {
			if len(video.Notes) != 2 || len(video.Tags) != 2 {
				t.Fatalf("the video holds %d notes and %d tags, want 2 of each", len(video.Notes), len(video.Tags))
			}
			for _, note := range video.Notes {
				if note.NotableType != "video" || note.NotableID != video.ID || owner(note.Notable) != fmt.Sprintf("video %d", video.ID) {
					t.Errorf("a note of video %d is on %s %d and holds %s, want the video", video.ID, note.NotableType, note.NotableID, owner(note.Notable))
				}
			}
		}
		if n := count(t, conn, "factorytest_posts"); n != 0 {
			t.Errorf("the notes' For created %d posts, want none, since Has gives each note its video", n)
		}

		types, err := db.Table("factorytest_taggables").On(conn).Pluck[string](ctx, "taggable_type")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(types, []string{"video", "video", "video", "video"}) {
			t.Errorf("the join rows' types are %v, want video for each of the 4", types)
		}

		post, err := posts.Has("notes", 1, notes).Create(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(post.Notes) != 1 || post.Notes[0].NotableType != "post" {
			t.Errorf("the post holds %+v, want one note of type post", post.Notes)
		}
	})
}
