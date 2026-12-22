package laravel_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/ai"
	"go.laravel.com/aitest"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

var altTextWriter = ai.Agent("alt-text-writer").
	Instructions("Describe images in English.").
	Tools(ai.WebSearch()).
	QueueOptions(queue.Options{Queue: "ai", Tries: 2})

// altTexts are the outcomes that saveAltText recorded.
var altTexts []string

type saveAltText struct{ AssetID string }

func (c saveAltText) Then(_ context.Context, response *ai.Response[string]) error {
	altTexts = append(altTexts, fmt.Sprintf("%s: %s (%s)", c.AssetID, response.Output, response.Model))
	return errors.New("the worker logs this without running the prompt again")
}

func (c saveAltText) Catch(_ context.Context, err error) error {
	altTexts = append(altTexts, fmt.Sprintf("%s: %v", c.AssetID, err))
	return nil
}

func TestAQueuedPromptCallsBackWithItsResponseOrError(t *testing.T) {
	upload := func(r *web.Request) *web.Response {
		in, err := r.Validate[struct {
			Image *web.Upload `json:"image" validate:"required"`
		}]()
		if err != nil {
			return web.Fail(err)
		}
		callback := saveAltText{AssetID: r.PathValue("asset")}
		_, err = altTextWriter.
			Instructions("Describe images in French.").
			Prompt("Describe this image.").
			Attach(ai.FromUpload(in.Image)).
			Model(ai.ModelID("claude-haiku-5-5")).
			Queue().
			Then(callback).
			Catch(callback).
			Dispatch(r)
		if err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}

	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		altTexts = nil
		useQueueTables(t, cfg, conn)
		options := queueOptions(cfg)
		options.Jobs = append(slices.Clone(options.Jobs), saveAltText{})
		options.Agents = []ai.QueueableAgent{altTextWriter}
		options.Routes = laravel.Routes{API: func(route *routing.Router, _ *config.Config) { route.Post("/assets/{asset}", upload) }}
		client := laraveltest.New(t, options)
		fake := aitest.New(client).PreventStrayPrompts()
		fake.Respond(aitest.Text("Un vélo rouge."), aitest.Overloaded(), aitest.Overloaded())

		for _, path := range []string{"/api/assets/7", "/api/assets/8"} {
			client.Upload(path, nil, webtest.FakeImage("image", "bike.png", 2, 2)).AssertNoContent()
		}
		fake.AssertNothingPrompted()
		client.Command("queue:work --queue=ai --stop-when-empty").AssertSuccessful()

		if len(altTexts) != 2 || altTexts[0] != "7: Un vélo rouge. (claude-haiku-5-5)" || altTexts[1][:3] != "8: " {
			t.Errorf("the callbacks recorded %q", altTexts)
		}
		fake.AssertPromptedCount(3)
		request := fake.Requests()[0].Request
		if request.Instructions != "Describe images in French." || len(request.Tools) != 1 {
			t.Errorf("the prompt ran with the instructions %q and %d tools", request.Instructions, len(request.Tools))
		}
		if image := request.Messages[0].Parts[1].Attachment; image == nil || image.Filename != "bike.png" || image.Data == "" {
			t.Errorf("the prompt ran with the attachment %+v", image)
		}

		prompt := altTextWriter.Prompt("Describe this image.")
		for name, refused := range map[string]ai.Pending[string]{
			"tools":              prompt.Tools(ai.WebFetch()),
			"a runtime provider": prompt.Provider(ai.Anthropic("secret")),
			"an unlisted agent":  ai.Prompt("Hello"),
		} {
			if _, err := refused.Queue().Delay(time.Minute).Dispatch(client.Context()); err == nil {
				t.Errorf("a prompt with %s was queued", name)
			}
		}
		client.AssertDatabaseCount("apptest_jobs", 0)
	})
}
