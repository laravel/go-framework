package model_test

import (
	"strings"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/model"
)

type checkAuthor struct {
	ID   int64
	Name string
}

type checkBadPost struct {
	ID       int64
	AuthorID int64
	Author   checkAuthor `model:"belongs_to"`
}

type checkComment struct {
	ID        int64
	BadPostID int64
	BadPost   *checkBadPost `model:"belongs_to"`
}

type checkNote struct {
	ID       int64
	AuthorID int64
	Author   *checkAuthor `model:"belongs_to"`
}

type checkTeam struct {
	ID      int64
	Members []checkMember `model:"has_many"`
}

type checkMember struct {
	ID     int64
	TeamID int64
	Team   *checkTeam `model:"belongs_to"`
}

type checkCommentable interface{ IsCommentable() }

type checkReply struct {
	ID              int64
	CommentableID   int64
	CommentableType string
	Commentable     checkCommentable `model:"morph_to"`
}

type checkVideo struct {
	ID int64
}

func (*checkVideo) IsCommentable() {}

type checkBadVideo struct {
	ID     int64
	Author checkAuthor `model:"belongs_to"`
}

func (*checkBadVideo) IsCommentable() {}

type checkBadTag struct {
	ID    int64
	Owner checkAuthor `model:"belongs_to"`
}

type checkBadSlice struct {
	ID    int64
	Items checkAuthor `model:"has_many"`
}

// checkHolder holds two models, each written wrongly.
type checkHolder struct {
	ID      int64
	PostID  int64
	Post    *checkBadPost `model:"belongs_to"`
	TagID   int64
	Tag     *checkBadTag `model:"belongs_to"`
	SliceID int64
	Slice   *checkBadSlice `model:"belongs_to"`
}

type loopA struct {
	ID    int64
	BID   int64
	B     *loopB `model:"belongs_to"`
	BadID int64
	Bad   *checkBadTag `model:"belongs_to"`
}

type loopB struct {
	ID  int64
	AID int64
	A   *loopA `model:"belongs_to"`
}

type checkSelf struct {
	ID       int64
	ParentID int64
	Parent   *checkSelf   `model:"belongs_to"`
	Children []checkSelf  `model:"has_many"`
	Tags     []checkLabel `model:"belongs_to_many"`
}

type checkLabel struct {
	ID   int64
	Name string
}

func mustPanicWith(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		t.Helper()
		got, _ := recover().(string)
		if !strings.Contains(got, want) {
			t.Errorf("panicked with %q, want a panic containing %q", got, want)
		}
	}()
	fn()
}

func TestReadingAModelReadsTheModelsItsRelationshipsHold(t *testing.T) {
	const want = "checkBadPost.Author is a belongs_to relationship, so it's a pointer to a model"

	// checkComment holds checkBadPost, which holds the mistake.
	mustPanicWith(t, want, func() { model.Query[checkComment]() })
	// A model that panics isn't kept, so the next read panics too.
	mustPanicWith(t, want, func() { model.Query[checkComment]() })
	mustPanicWith(t, want, func() { model.Query[checkBadPost]() })
}

func TestReadingAModelWhoseRelationshipsLoopEnds(t *testing.T) {
	model.Query[checkTeam]()
	model.Query[checkMember]()
}

func TestCheckReturnsEachMistakeInTheModelsGraph(t *testing.T) {
	conn := db.Unavailable(nil)

	if err := model.Check(conn, checkNote{}, &checkTeam{}); err != nil {
		t.Errorf("Check returned %v for models written correctly, want nil", err)
	}

	err := model.Check(conn, checkNote{}, checkComment{}, checkBadPost{})
	if err == nil || !strings.Contains(err.Error(), "checkBadPost.Author is a belongs_to relationship") {
		t.Errorf("Check returned %v, want the mistake in checkBadPost", err)
	}

	err = model.Check(conn, "post")
	if err == nil || !strings.Contains(err.Error(), "Check was given string, which isn't a model") {
		t.Errorf("Check returned %v for a string, want an error that it isn't a model", err)
	}
}

func TestCheckFollowsAMorphToRelationshipToItsMorphModels(t *testing.T) {
	err := model.Check(db.Unavailable(nil), checkReply{})
	if err == nil || !strings.Contains(err.Error(), "laravel.Options.Morphs lists none") {
		t.Errorf("Check returned %v with no morph models, want an error that Morphs lists none", err)
	}

	if err := model.Check(db.Unavailable(nil).WithMorphs(checkVideo{}), checkReply{}); err != nil {
		t.Errorf("Check returned %v with a morph model, want nil", err)
	}

	err = model.Check(db.Unavailable(nil).WithMorphs(checkBadVideo{}), checkReply{})
	if err == nil || !strings.Contains(err.Error(), "checkBadVideo.Author is a belongs_to relationship") {
		t.Errorf("Check returned %v, want the mistake in the morph model checkBadVideo", err)
	}
}

func TestCheckNamesTheMistakeInEachModelItReaches(t *testing.T) {
	err := model.Check(db.Unavailable(nil), checkHolder{})
	if err == nil {
		t.Fatal("Check returned nil, want an error for each model written wrongly")
	}
	for _, want := range []string{
		"checkBadPost.Author is a belongs_to relationship",
		"checkBadTag.Owner is a belongs_to relationship",
		"checkBadSlice.Items is a has_many relationship, so it's a slice of models",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Check returned %v, want it to contain %q", err, want)
		}
	}
}

func TestAModelInALoopWithABadModelPanicsEachTimeItIsRead(t *testing.T) {
	const want = "checkBadTag.Owner is a belongs_to relationship"

	// loopA holds loopB and the bad model, and loopB holds loopA.
	mustPanicWith(t, want, func() { model.Query[loopA]() })
	mustPanicWith(t, want, func() { model.Query[loopB]() })
	mustPanicWith(t, want, func() { model.Query[loopA]() })
}

func TestCheckAcceptsModelsThatHoldThemselves(t *testing.T) {
	if err := model.Check(db.Unavailable(nil), checkSelf{}); err != nil {
		t.Errorf("Check returned %v for a model that holds itself and a belongs_to_many relationship, want nil", err)
	}
	model.Query[checkSelf]()
}
