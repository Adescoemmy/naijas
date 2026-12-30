package user

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
)

// PublicViewFor returns u's PublicView enriched with kyc_status (from
// creator_profiles, "none" when there is no profile) and wallet_balance
// (from coin_wallets, 0 when there is no wallet row yet). One query with
// LEFT JOINs so login/GetMe don't need three round trips. On any error it
// falls back to the unenriched view rather than failing the request —
// these are display fields, not authz inputs.
func (r *Repository) PublicViewFor(ctx context.Context, u *User) PublicView {
	view := u.ToPublicView()
	// Resolve with storage too: ToPublicView alone cannot turn an
	// upload key into a display URL (OAuth-created users reach here
	// without a repository scan).
	view.AvatarURL = r.imageURL(u.AvatarURL)
	if r == nil || r.pool == nil || u == nil {
		return view
	}
	var kyc *string
	var balance *int
	var bio, banner, location *string
	var twoFA bool
	var prefsRaw []byte
	// migrations/005 columns first: users.bio/banner_url win over the
	// creator_profiles copies so profile-screen edits show everywhere.
	err := r.pool.QueryRow(ctx, `
		SELECT cp.kyc_status, cw.balance,
			COALESCE(usr.bio, cp.bio), COALESCE(usr.banner_url, cp.banner_url),
			usr.location, usr.twofa_enabled, usr.preferences
		FROM users usr
		LEFT JOIN creator_profiles cp ON cp.user_id = usr.id
		LEFT JOIN coin_wallets cw ON cw.user_id = usr.id
		WHERE usr.id = $1`, u.ID).Scan(&kyc, &balance, &bio, &banner, &location, &twoFA, &prefsRaw)
	if err != nil {
		// Pre-005 database: retry with only the original columns so
		// login/GetMe keep working until the migration runs.
		err = r.pool.QueryRow(ctx, `
			SELECT cp.kyc_status, cw.balance, cp.bio, cp.banner_url
			FROM users usr
			LEFT JOIN creator_profiles cp ON cp.user_id = usr.id
			LEFT JOIN coin_wallets cw ON cw.user_id = usr.id
			WHERE usr.id = $1`, u.ID).Scan(&kyc, &balance, &bio, &banner)
		if err != nil {
			return view
		}
	}
	if kyc != nil && *kyc != "" {
		view.KycStatus = *kyc
	}
	if balance != nil {
		view.WalletBalance = *balance
	}
	view.Bio = bio
	view.BannerURL = r.imageURL(banner)
	view.Location = location
	view.TwoFAEnabled = twoFA
	if len(prefsRaw) > 0 {
		var prefs map[string]interface{}
		if json.Unmarshal(prefsRaw, &prefs) == nil && len(prefs) > 0 {
			view.Preferences = prefs
		}
	}
	return view
}

// PublicViewsFor enriches a page of users in one query (admin user list),
// keyed by user id. Missing entries mean "use ToPublicView defaults".
func (r *Repository) PublicViewsFor(ctx context.Context, users []User) map[uuid.UUID]PublicView {
	out := make(map[uuid.UUID]PublicView, len(users))
	if r == nil || r.pool == nil || len(users) == 0 {
		return out
	}
	ids := make([]uuid.UUID, 0, len(users))
	byID := make(map[uuid.UUID]*User, len(users))
	for i := range users {
		ids = append(ids, users[i].ID)
		byID[users[i].ID] = &users[i]
	}
	rows, err := r.pool.Query(ctx, `
		SELECT usr.id, cp.kyc_status, cw.balance
		FROM users usr
		LEFT JOIN creator_profiles cp ON cp.user_id = usr.id
		LEFT JOIN coin_wallets cw ON cw.user_id = usr.id
		WHERE usr.id = ANY($1)`, ids)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var kyc *string
		var balance *int
		if err := rows.Scan(&id, &kyc, &balance); err != nil {
			continue
		}
		u := byID[id]
		if u == nil {
			continue
		}
		view := u.ToPublicView()
		view.AvatarURL = r.imageURL(u.AvatarURL)
		if kyc != nil && *kyc != "" {
			view.KycStatus = *kyc
		}
		if balance != nil {
			view.WalletBalance = *balance
		}
		out[id] = view
	}
	return out
}
