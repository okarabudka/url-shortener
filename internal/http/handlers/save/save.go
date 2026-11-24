// Package save serves POST /url: it stores a URL under a given or generated alias.
package save

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/render"
	"github.com/go-playground/validator/v10"

	resp "github.com/okarabudka/url-shortener/internal/lib/api/response"
	"github.com/okarabudka/url-shortener/internal/lib/logger/sl"
	"github.com/okarabudka/url-shortener/internal/lib/random"
	"github.com/okarabudka/url-shortener/internal/storage"
)

// MaxBodyBytes caps the request body: a URL of at most 2048 characters plus an alias fits with room to spare.
const MaxBodyBytes = 4 << 10

// MaxAliasAttempts bounds how often a generated alias is regenerated after it collides with a stored one.
const MaxAliasAttempts = 5

// Request is the body of POST /url.
type Request struct {
	// http_url only accepts http and https, so links cannot point to javascript: or file: URLs.
	URL   string `json:"url" validate:"required,http_url,max=2048"`
	Alias string `json:"alias,omitempty" validate:"omitempty,alphanum,max=32"`
}

// Response is the body of a successful POST /url.
type Response struct {
	resp.Response
	Alias string `json:"alias,omitempty"`
}

// URLSaver stores a URL under an alias.
type URLSaver interface {
	SaveURL(urlToSave string, alias string) (int64, error)
}

// New returns the save handler. Aliases generated for requests without one have aliasLength characters.
func New(log *slog.Logger, urlSaver URLSaver, aliasLength int) http.HandlerFunc {
	validate := validator.New()

	return func(w http.ResponseWriter, r *http.Request) {
		const op = "handlers.save.New"

		log := log.With(
			slog.String("op", op),
			slog.String("request_id", middleware.GetReqID(r.Context())),
		)

		var req Request

		err := render.DecodeJSON(http.MaxBytesReader(w, r.Body, MaxBodyBytes), &req)
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			log.Error("request body too large", slog.Int64("limit", tooLarge.Limit))

			render.Status(r, http.StatusRequestEntityTooLarge)
			render.JSON(w, r, resp.Error("request body too large"))

			return
		}
		if errors.Is(err, io.EOF) {
			log.Error("request body is empty")

			render.Status(r, http.StatusBadRequest)
			render.JSON(w, r, resp.Error("empty request"))

			return
		}
		if err != nil {
			log.Error("failed to decode request body", sl.Err(err))

			render.Status(r, http.StatusBadRequest)
			render.JSON(w, r, resp.Error("failed to decode request"))

			return
		}

		// The URL itself may carry tokens or personal data, so only its length is logged.
		log.Info("request body decoded", slog.String("alias", req.Alias), slog.Int("url_length", len(req.URL)))

		if err := validate.Struct(req); err != nil {
			var validateErr validator.ValidationErrors
			errors.As(err, &validateErr)

			log.Error("invalid request", sl.Err(err))

			render.Status(r, http.StatusBadRequest)
			render.JSON(w, r, resp.ValidationError(validateErr))

			return
		}

		alias, id, err := saveURL(urlSaver, req, aliasLength)
		if errors.Is(err, storage.ErrURLExists) && req.Alias != "" {
			log.Info("alias already exists", slog.String("alias", alias))

			render.Status(r, http.StatusConflict)
			render.JSON(w, r, resp.Error("alias already exists"))

			return
		}
		if err != nil {
			log.Error("failed to add url", sl.Err(err))

			render.Status(r, http.StatusInternalServerError)
			render.JSON(w, r, resp.Error("failed to add url"))

			return
		}

		log.Info("url added", slog.Int64("id", id))

		render.Status(r, http.StatusCreated)
		render.JSON(w, r, Response{
			Response: resp.OK(),
			Alias:    alias,
		})
	}
}

// saveURL stores the URL under the requested alias, or under a generated one. A generated alias that
// is already taken is replaced by a new one, at most MaxAliasAttempts times in total.
func saveURL(urlSaver URLSaver, req Request, aliasLength int) (string, int64, error) {
	if req.Alias != "" {
		id, err := urlSaver.SaveURL(req.URL, req.Alias)

		return req.Alias, id, err
	}

	var (
		alias string
		id    int64
		err   error
	)
	for range MaxAliasAttempts {
		alias = random.NewRandomString(aliasLength)

		id, err = urlSaver.SaveURL(req.URL, alias)
		if !errors.Is(err, storage.ErrURLExists) {
			return alias, id, err
		}
	}

	return alias, id, fmt.Errorf("no free alias after %d attempts: %w", MaxAliasAttempts, err)
}
