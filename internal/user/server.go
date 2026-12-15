package user

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	userv1 "github.com/quangnhut/goshop/gen/goshop/user/v1"
	"github.com/quangnhut/goshop/internal/platform/apperr"
	"github.com/quangnhut/goshop/internal/user/db"
)

// Server exposes Service over gRPC.
type Server struct {
	userv1.UnimplementedUserServiceServer
	svc *Service
}

// NewServer returns a Server.
func NewServer(svc *Service) *Server { return &Server{svc: svc} }

// Register implements userv1.UserServiceServer.
func (s *Server) Register(ctx context.Context, r *userv1.RegisterRequest) (*userv1.User, error) {
	return reply(s.svc.Register(ctx, r.GetEmail(), r.GetPassword(), r.GetName()))
}

// Login implements userv1.UserServiceServer.
func (s *Server) Login(ctx context.Context, r *userv1.LoginRequest) (*userv1.TokenPair, error) {
	return tokenReply(s.svc.Login(ctx, r.GetEmail(), r.GetPassword()))
}

// Refresh implements userv1.UserServiceServer.
func (s *Server) Refresh(ctx context.Context, r *userv1.RefreshRequest) (*userv1.TokenPair, error) {
	return tokenReply(s.svc.Refresh(ctx, r.GetRefreshToken()))
}

// Logout implements userv1.UserServiceServer.
func (s *Server) Logout(ctx context.Context, r *userv1.LogoutRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, s.svc.Logout(ctx, r.GetRefreshToken())
}

// GetUser implements userv1.UserServiceServer.
func (s *Server) GetUser(ctx context.Context, r *userv1.GetUserRequest) (*userv1.User, error) {
	id, err := uuid.Parse(r.GetId())
	if err != nil {
		return nil, apperr.Invalid("invalid user ID")
	}
	return reply(s.svc.User(ctx, id))
}

// UpdateProfile implements userv1.UserServiceServer.
func (s *Server) UpdateProfile(ctx context.Context, r *userv1.UpdateProfileRequest) (*userv1.User, error) {
	id, err := uuid.Parse(r.GetId())
	if err != nil {
		return nil, apperr.Invalid("invalid user ID")
	}
	return reply(s.svc.UpdateName(ctx, id, r.GetName()))
}

func reply(u db.User, err error) (*userv1.User, error) {
	if err != nil {
		return nil, err
	}
	return &userv1.User{
		Id: u.ID.String(), Email: u.Email, Name: u.Name, Role: u.Role, CreatedAt: timestamppb.New(u.CreatedAt),
	}, nil
}

func tokenReply(t Tokens, err error) (*userv1.TokenPair, error) {
	if err != nil {
		return nil, err
	}
	return &userv1.TokenPair{
		AccessToken: t.Access, RefreshToken: t.Refresh, ExpiresInSeconds: int64(t.ExpiresIn.Seconds()),
	}, nil
}
