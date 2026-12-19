package link

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cuongnt02/link-shortener/internal/store"
)

var (
	// ErrInvalidURL shows that the URL is not in a valid format
	ErrInvalidURL = errors.New("invalid URL")
	// ErrNotFound shows that the code is not found in the storage
	ErrNotFound = errors.New("not found")
	// ErrMaxAttemptsReached shows the maximum attempts have been made for generating code and failed
	ErrMaxAttemptsReached = errors.New("max attempts reached generating code")
	ErrInvalidAlias       = errors.New("invalid alias")
	ErrInvalidTTL         = errors.New("ttl is not valid")
	ErrAliasTaken         = errors.New("the alias is being used")
	ErrExpired            = errors.New("link expired")
)

// MaxAttempts defines number of attempts should be made generating code before throwing error
const MaxAttempts = 5

var reservedAliases = []string{"shorten", "health", "stats"}

// Generator is a convenient type to defined how the code generator should behave
type Generator func() (string, error)

var aliasPattern = regexp.MustCompile(`^[\w\-]{3,32}$`)

type Link struct {
	Code      string
	URL       string
	CreatedAt time.Time
	ExpiresAt time.Time
	Clicks    int64
}

type ShortenInput struct {
	URL   string
	Alias string
	TTL   time.Duration
}

// Store defines a service layer storing functionality for the internal store
// Save must return store.ErrCodeExists when the code is already taken
// Get must return store.ErrNotFound when the code is missing
type Store interface {
	Save(ctx context.Context, l store.Link) error
	Get(ctx context.Context, code string) (store.Link, error)
	IncrementClicks(ctx context.Context, code string) error
}

// Service defines a layer for logic rules handling before http layer
type Service struct {
	store     Store
	generator Generator
	now       func() time.Time
}

// NewService creates a reference to a Service
func NewService(st Store, generator Generator, now func() time.Time) *Service {
	return &Service{
		store:     st,
		generator: generator,
		now:       now,
	}
}

// Shorten validates the url passed, generate a random code and store into the service store
func (svc *Service) Shorten(ctx context.Context, in ShortenInput) (Link, error) {
	if err := validateURL(in.URL); err != nil {
		return Link{}, fmt.Errorf("validating url: %w", err)
	}

	if in.Alias != "" {
		if err := validateAlias(in.Alias); err != nil {
			return Link{}, fmt.Errorf("shorten: %w", err)
		}
	}

	if in.TTL != 0 && in.TTL < 1*time.Second {
		return Link{}, fmt.Errorf("shorten: validating TTL: %w", ErrInvalidTTL)
	}

	createdAt := svc.now().UTC().Truncate(time.Second)
	var expiresAt time.Time
	if in.TTL > 0 {
		expiresAt = createdAt.Add(in.TTL).Truncate(time.Second)
	}

	if in.Alias != "" {
		link := store.Link{
			Code:      in.Alias,
			URL:       in.URL,
			CreatedAt: createdAt,
			ExpiresAt: expiresAt,
			Clicks:    0,
		}
		err := svc.store.Save(ctx, link)
		if err != nil {
			switch {
			case errors.Is(err, store.ErrCodeExists):
				return Link{}, fmt.Errorf("saving alias as shortened link: %w", ErrAliasTaken)
			default:
				return Link{}, fmt.Errorf("saving alias unexpected error: %w", err)
			}
		}
		return Link(link), nil
	}

	for range MaxAttempts {
		code, err := svc.generator()
		if err != nil {
			return Link{}, fmt.Errorf("generating code: %w", err)
		}

		link := Link{
			Code:      code,
			URL:       in.URL,
			CreatedAt: createdAt,
			ExpiresAt: expiresAt,
			Clicks:    0,
		}

		err = svc.store.Save(ctx, store.Link(link))
		if err == nil {
			return Link(link), nil
		}
		if errors.Is(err, store.ErrCodeExists) {
			continue
		}
		return Link{}, fmt.Errorf("saving link: %w", err)
	}
	return Link{}, fmt.Errorf("generating code: %w", ErrMaxAttemptsReached)
}

// Resolve get the passed code from the store, which used for redirecting request
func (svc *Service) Resolve(ctx context.Context, code string) (string, error) {
	link, err := svc.getLink(ctx, code)
	if err != nil {
		return "", fmt.Errorf("getting the link from store: %w", err)
	}
	if !link.ExpiresAt.IsZero() {
		currentTime := svc.now()
		if !currentTime.Before(link.ExpiresAt) {
			return "", fmt.Errorf("validate expiration: %w", ErrExpired)
		}
	}

	err = svc.store.IncrementClicks(ctx, link.Code)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("increasing clicks: %w", err)
	}

	return link.URL, nil
}

func (svc *Service) Stats(ctx context.Context, code string) (Link, error) {
	link, err := svc.getLink(ctx, code)
	if err != nil {
		return Link{}, fmt.Errorf("getting the link from store: %w", err)
	}
	return link, nil
}

func (svc *Service) getLink(ctx context.Context, code string) (Link, error) {
	link, err := svc.store.Get(ctx, code)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return Link{}, fmt.Errorf("resolving code %q: %w", code, ErrNotFound)
	case err != nil:
		return Link{}, fmt.Errorf("resolving code %q: %w", code, err)
	}
	return Link(link), nil
}

func validateURL(rawURL string) error {
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%w: parsing url %w", ErrInvalidURL, err)
	}

	scheme := parsedURL.Scheme
	if scheme != "https" && scheme != "http" {
		return fmt.Errorf("%w: unsupported scheme %q", ErrInvalidURL, scheme)
	}

	host := parsedURL.Host
	if host == "" {
		return fmt.Errorf("%w: host is empty", ErrInvalidURL)
	}

	return nil
}

func validateAlias(alias string) error {

	if !aliasPattern.MatchString(alias) {
		return fmt.Errorf("validate alias: %w", ErrInvalidAlias)
	}

	if slices.Contains(reservedAliases, strings.ToLower(alias)) {
		return fmt.Errorf("validate alias: %w", ErrInvalidAlias)
	}

	return nil
}
