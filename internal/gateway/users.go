package gateway

import (
	"net/http"
	"time"

	userv1 "github.com/quangnhut/goshop/gen/goshop/user/v1"
)

// RegisterRequest creates an account.
type RegisterRequest struct {
	Email    string `json:"email" validate:"required,email,max=254" example:"an@example.com"`
	Password string `json:"password" validate:"required,min=8,max=72" example:"correct-horse"`
	Name     string `json:"name" validate:"required,max=100" example:"An Nguyen"`
}

// LoginRequest holds credentials.
type LoginRequest struct {
	Email    string `json:"email" validate:"required,max=254" example:"an@example.com"`
	Password string `json:"password" validate:"required,max=200" example:"correct-horse"`
}

// RefreshRequest holds a refresh token.
type RefreshRequest struct {
	RefreshToken string `json:"refresh_token" validate:"required,max=200"`
}

// ProfileRequest changes the caller's profile.
type ProfileRequest struct {
	Name string `json:"name" validate:"required,max=100" example:"An Nguyen"`
}

// User is an account.
type User struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	Role      string    `json:"role" enums:"customer,admin"`
	CreatedAt time.Time `json:"created_at"`
}

// Tokens is a new session.
type Tokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type" example:"Bearer"`
	ExpiresIn    int64  `json:"expires_in"` // seconds
}

// register godoc
//
//	@Summary	Create a customer account
//	@Tags		auth
//	@Accept		json
//	@Produce	json
//	@Param		body	body		RegisterRequest	true	"Account"
//	@Success	201		{object}	User
//	@Failure	400		{object}	ErrorResponse
//	@Failure	409		{object}	ErrorResponse
//	@Failure	429		{object}	ErrorResponse
//	@Router		/auth/register [post]
func (g *Gateway) register(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[RegisterRequest](w, r)
	if err != nil {
		return err
	}
	u, err := g.users.Register(r.Context(), &userv1.RegisterRequest{Email: in.Email, Password: in.Password, Name: in.Name})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, userJSON(u))
}

// login godoc
//
//	@Summary	Log in
//	@Tags		auth
//	@Accept		json
//	@Produce	json
//	@Param		body	body		LoginRequest	true	"Credentials"
//	@Success	200		{object}	Tokens
//	@Failure	400		{object}	ErrorResponse
//	@Failure	401		{object}	ErrorResponse
//	@Failure	429		{object}	ErrorResponse
//	@Router		/auth/login [post]
func (g *Gateway) login(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[LoginRequest](w, r)
	if err != nil {
		return err
	}
	t, err := g.users.Login(r.Context(), &userv1.LoginRequest{Email: in.Email, Password: in.Password})
	if err != nil {
		return err
	}
	return writeTokens(w, t)
}

// refresh godoc
//
//	@Summary		Swap a refresh token for a new session
//	@Description	Refresh tokens work once. Reusing one revokes the whole session.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		RefreshRequest	true	"Refresh token"
//	@Success		200		{object}	Tokens
//	@Failure		400		{object}	ErrorResponse
//	@Failure		401		{object}	ErrorResponse
//	@Failure		429		{object}	ErrorResponse
//	@Router			/auth/refresh [post]
func (g *Gateway) refresh(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[RefreshRequest](w, r)
	if err != nil {
		return err
	}
	t, err := g.users.Refresh(r.Context(), &userv1.RefreshRequest{RefreshToken: in.RefreshToken})
	if err != nil {
		return err
	}
	return writeTokens(w, t)
}

// logout godoc
//
//	@Summary	End a session
//	@Tags		auth
//	@Accept		json
//	@Param		body	body	RefreshRequest	true	"Refresh token"
//	@Success	204
//	@Failure	400	{object}	ErrorResponse
//	@Router		/auth/logout [post]
func (g *Gateway) logout(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[RefreshRequest](w, r)
	if err != nil {
		return err
	}
	if _, err := g.users.Logout(r.Context(), &userv1.LogoutRequest{RefreshToken: in.RefreshToken}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// getProfile godoc
//
//	@Summary	Get the caller's profile
//	@Tags		profile
//	@Produce	json
//	@Security	Bearer
//	@Success	200	{object}	User
//	@Failure	401	{object}	ErrorResponse
//	@Router		/me [get]
func (g *Gateway) getProfile(w http.ResponseWriter, r *http.Request) error {
	u, err := g.users.GetUser(r.Context(), &userv1.GetUserRequest{Id: identity(r.Context()).UserID})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, userJSON(u))
}

// updateProfile godoc
//
//	@Summary	Change the caller's profile
//	@Tags		profile
//	@Accept		json
//	@Produce	json
//	@Security	Bearer
//	@Param		body	body		ProfileRequest	true	"Profile"
//	@Success	200		{object}	User
//	@Failure	400		{object}	ErrorResponse
//	@Failure	401		{object}	ErrorResponse
//	@Router		/me [patch]
func (g *Gateway) updateProfile(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[ProfileRequest](w, r)
	if err != nil {
		return err
	}
	u, err := g.users.UpdateProfile(r.Context(), &userv1.UpdateProfileRequest{Id: identity(r.Context()).UserID, Name: in.Name})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, userJSON(u))
}

func writeTokens(w http.ResponseWriter, t *userv1.TokenPair) error {
	w.Header().Set("Cache-Control", "no-store")
	return writeJSON(w, http.StatusOK, Tokens{
		AccessToken: t.GetAccessToken(), RefreshToken: t.GetRefreshToken(), TokenType: "Bearer", ExpiresIn: t.GetExpiresInSeconds(),
	})
}

func userJSON(u *userv1.User) User {
	return User{ID: u.GetId(), Email: u.GetEmail(), Name: u.GetName(), Role: u.GetRole(), CreatedAt: u.GetCreatedAt().AsTime()}
}
