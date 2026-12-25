// Package contacts stores the people an owner has dealt with at an employer,
// recorded against one of their applications. Every value is typed by the
// owner; nothing is looked up, inferred or sent anywhere.
package contacts

import (
	"context"
	"database/sql"
	"errors"
	"net/mail"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"hireloop/api/internal/applications"
)

const (
	MaxName  = 120
	MaxTitle = 120
	MaxEmail = 254
	MaxLink  = 2048
	MaxNotes = 1000
	// MaxPerApplication bounds how many contacts one application can hold.
	MaxPerApplication = 20
	// MaxListAll bounds the whole-account read.
	MaxListAll = 2000
)

var (
	ErrInvalid  = errors.New("contacts: invalid contact")
	ErrNotFound = errors.New("contacts: not found")
	ErrLimit    = errors.New("contacts: too many contacts for this application")
)

type Contact struct {
	ID            string    `json:"id"`
	ApplicationID string    `json:"application_id"`
	Name          string    `json:"name"`
	Title         string    `json:"title"`
	Email         string    `json:"email"`
	Link          string    `json:"link"`
	Notes         string    `json:"notes"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type Input struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	Email string `json:"email"`
	Link  string `json:"link"`
	Notes string `json:"notes"`
}

// Patch changes only the fields that are present.
type Patch struct {
	Name  *string `json:"name"`
	Title *string `json:"title"`
	Email *string `json:"email"`
	Link  *string `json:"link"`
	Notes *string `json:"notes"`
}

func (p Patch) Empty() bool {
	return p.Name == nil && p.Title == nil && p.Email == nil && p.Link == nil && p.Notes == nil
}

// Store is the owner-scoped contact store. Every method takes the verified
// owner; an application or contact owned by someone else reads as not found.
type Store interface {
	Create(ctx context.Context, owner, applicationID string, in Input) (Contact, error)
	List(ctx context.Context, owner, applicationID string) ([]Contact, error)
	// ListAll returns up to MaxListAll of the owner's contacts across every
	// application, oldest first, for views that group by company. truncated
	// reports that more exist, so a caller never mistakes the cap for the
	// whole list.
	ListAll(ctx context.Context, owner string) (items []Contact, truncated bool, err error)
	Update(ctx context.Context, owner, id string, patch Patch) (Contact, error)
	Delete(ctx context.Context, owner, id string) error
}

// Normalize trims every field and validates the result.
func Normalize(in Input) (Input, error) {
	out := Input{
		Name:  strings.TrimSpace(in.Name),
		Title: strings.TrimSpace(in.Title),
		Email: strings.TrimSpace(in.Email),
		Link:  strings.TrimSpace(in.Link),
		Notes: strings.TrimSpace(in.Notes),
	}
	if out.Name == "" || utf8.RuneCountInString(out.Name) > MaxName {
		return Input{}, ErrInvalid
	}
	if utf8.RuneCountInString(out.Title) > MaxTitle || utf8.RuneCountInString(out.Notes) > MaxNotes {
		return Input{}, ErrInvalid
	}
	if out.Email != "" && !validEmail(out.Email) {
		return Input{}, ErrInvalid
	}
	if out.Link != "" && !validLink(out.Link) {
		return Input{}, ErrInvalid
	}
	return out, nil
}

// validEmail accepts a bare address only: no display name, no list, no angle
// brackets.
func validEmail(value string) bool {
	if len(value) > MaxEmail {
		return false
	}
	parsed, err := mail.ParseAddress(value)
	return err == nil && parsed.Address == value && parsed.Name == ""
}

func validLink(value string) bool {
	if len(value) > MaxLink {
		return false
	}
	parsed, err := url.Parse(value)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" && parsed.User == nil
}

// PostgresStore keeps contacts in public.application_contacts.
type PostgresStore struct{ DB *sql.DB }

const columns = `id::text, application_id::text, name, title, email, link, notes, created_at, updated_at`

func scan(row interface{ Scan(...any) error }) (Contact, error) {
	var c Contact
	err := row.Scan(&c.ID, &c.ApplicationID, &c.Name, &c.Title, &c.Email, &c.Link, &c.Notes, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

func (s PostgresStore) Create(ctx context.Context, owner, applicationID string, in Input) (Contact, error) {
	clean, err := Normalize(in)
	if err != nil {
		return Contact{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Contact{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := applications.LockOwner(ctx, tx, owner); err != nil {
		return Contact{}, err
	}
	// Lock the owned application row so concurrent creates cannot both pass
	// the per-application limit, and so a foreign application reads as absent.
	var locked string
	if err := tx.QueryRowContext(ctx,
		`SELECT id::text FROM public.applications WHERE id = $1::uuid AND user_id = $2 FOR UPDATE`,
		applicationID, owner).Scan(&locked); errors.Is(err, sql.ErrNoRows) {
		return Contact{}, ErrNotFound
	} else if err != nil {
		return Contact{}, err
	}
	var count int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM public.application_contacts WHERE application_id = $1::uuid AND user_id = $2`,
		applicationID, owner).Scan(&count); err != nil {
		return Contact{}, err
	}
	if count >= MaxPerApplication {
		return Contact{}, ErrLimit
	}
	c, err := scan(tx.QueryRowContext(ctx,
		`INSERT INTO public.application_contacts (user_id, application_id, name, title, email, link, notes)
		 VALUES ($1, $2::uuid, $3, $4, $5, $6, $7) RETURNING `+columns,
		owner, applicationID, clean.Name, clean.Title, clean.Email, clean.Link, clean.Notes))
	if err != nil {
		return Contact{}, err
	}
	return c, tx.Commit()
}

func (s PostgresStore) List(ctx context.Context, owner, applicationID string) ([]Contact, error) {
	var exists bool
	if err := s.DB.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM public.applications WHERE id = $1::uuid AND user_id = $2)`,
		applicationID, owner).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+columns+` FROM public.application_contacts
		 WHERE application_id = $1::uuid AND user_id = $2 ORDER BY created_at, id`,
		applicationID, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Contact{}
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// listAllLimit is MaxListAll; tests lower it to exercise truncation.
var listAllLimit = MaxListAll

func (s PostgresStore) ListAll(ctx context.Context, owner string) ([]Contact, bool, error) {
	limit := listAllLimit
	// One extra row tells a full page apart from a truncated one.
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+columns+` FROM public.application_contacts WHERE user_id = $1 ORDER BY created_at, id LIMIT $2`,
		owner, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []Contact{}
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

func (s PostgresStore) Update(ctx context.Context, owner, id string, patch Patch) (Contact, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Contact{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := applications.LockOwner(ctx, tx, owner); err != nil {
		return Contact{}, err
	}
	current, err := scan(tx.QueryRowContext(ctx,
		`SELECT `+columns+` FROM public.application_contacts WHERE id = $1::uuid AND user_id = $2 FOR UPDATE`,
		id, owner))
	if errors.Is(err, sql.ErrNoRows) {
		return Contact{}, ErrNotFound
	} else if err != nil {
		return Contact{}, err
	}
	merged := Input{Name: current.Name, Title: current.Title, Email: current.Email, Link: current.Link, Notes: current.Notes}
	if patch.Name != nil {
		merged.Name = *patch.Name
	}
	if patch.Title != nil {
		merged.Title = *patch.Title
	}
	if patch.Email != nil {
		merged.Email = *patch.Email
	}
	if patch.Link != nil {
		merged.Link = *patch.Link
	}
	if patch.Notes != nil {
		merged.Notes = *patch.Notes
	}
	clean, err := Normalize(merged)
	if err != nil {
		return Contact{}, err
	}
	updated, err := scan(tx.QueryRowContext(ctx,
		`UPDATE public.application_contacts
		 SET name = $3, title = $4, email = $5, link = $6, notes = $7, updated_at = now()
		 WHERE id = $1::uuid AND user_id = $2 RETURNING `+columns,
		id, owner, clean.Name, clean.Title, clean.Email, clean.Link, clean.Notes))
	if err != nil {
		return Contact{}, err
	}
	return updated, tx.Commit()
}

func (s PostgresStore) Delete(ctx context.Context, owner, id string) error {
	result, err := s.DB.ExecContext(ctx,
		`DELETE FROM public.application_contacts WHERE id = $1::uuid AND user_id = $2`, id, owner)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Export returns every contact for the given owner keys, oldest first, for the
// account archive.
func Export(ctx context.Context, tx *sql.Tx, owners []string) ([]Contact, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT `+columns+` FROM public.application_contacts WHERE user_id = ANY($1::text[]) ORDER BY created_at, id`,
		owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Contact{}
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
