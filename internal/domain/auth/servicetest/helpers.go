package servicetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/repository"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/service"
)

// MockTokenManager implements TokenManager for tests.
type MockTokenManager struct {
	GenerateFunc     func(userID, email, username, role string) (*service.TokenPair, error)
	AccessFunc       func(token string) (*service.Claims, error)
	RefreshFunc      func(token string) (*service.Claims, error)
	MFAChallengeFunc func(userID, email, username, role string) (string, time.Time, error)
	MFAValidateFunc  func(token string) (*service.Claims, error)
}

func (m *MockTokenManager) GenerateTokenPair(userID, email, username, role string) (*service.TokenPair, error) {
	if m.GenerateFunc != nil {
		return m.GenerateFunc(userID, email, username, role)
	}
	return &service.TokenPair{AccessToken: "access", RefreshToken: "refresh", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (m *MockTokenManager) ValidateAccessToken(tokenString string) (*service.Claims, error) {
	if m.AccessFunc != nil {
		return m.AccessFunc(tokenString)
	}
	return &service.Claims{UserID: "user"}, nil
}

func (m *MockTokenManager) ValidateRefreshToken(tokenString string) (*service.Claims, error) {
	if m.RefreshFunc != nil {
		return m.RefreshFunc(tokenString)
	}
	return &service.Claims{UserID: "user"}, nil
}

func (m *MockTokenManager) GenerateMFAChallengeToken(userID, email, username, role string) (string, time.Time, error) {
	if m.MFAChallengeFunc != nil {
		return m.MFAChallengeFunc(userID, email, username, role)
	}
	// The default carries the user id so a test can assert which user was
	// challenged without wiring a real signer.
	return "mfa-challenge-" + userID, time.Now().Add(5 * time.Minute), nil
}

func (m *MockTokenManager) ValidateMFAChallengeToken(tokenString string) (*service.Claims, error) {
	if m.MFAValidateFunc != nil {
		return m.MFAValidateFunc(tokenString)
	}
	if id, ok := strings.CutPrefix(tokenString, "mfa-challenge-"); ok {
		return &service.Claims{UserID: id}, nil
	}
	return nil, errors.New("not an MFA challenge token")
}

// MockEmailSender captures sent emails for assertions.
type MockEmailSender struct {
	verificationSent atomic.Bool
	resetSent        atomic.Bool
	welcomeSent      atomic.Bool

	mu               sync.Mutex
	emailChangeTo    string
	emailChangeToken string
}

func (m *MockEmailSender) SendVerificationEmail(_, _, _ string) error {
	m.verificationSent.Store(true)
	return nil
}

func (m *MockEmailSender) SendPasswordResetEmail(_, _, _ string) error {
	m.resetSent.Store(true)
	return nil
}

func (m *MockEmailSender) SendWelcomeEmail(_, _ string) error {
	m.welcomeSent.Store(true)
	return nil
}

// Captures the address and token so a test can assert the confirmation went to
// the new address rather than the current one, which is the property that
// makes the flow worth having.
func (m *MockEmailSender) SendEmailChangeConfirmation(toEmail, _, token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.emailChangeTo = toEmail
	m.emailChangeToken = token
	return nil
}

// EmailChangeConfirmation returns the address and token of the last
// confirmation sent, or empty strings if none was.
func (m *MockEmailSender) EmailChangeConfirmation() (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.emailChangeTo, m.emailChangeToken
}

func (m *MockEmailSender) VerificationSent() bool {
	return m.verificationSent.Load()
}

func (m *MockEmailSender) ResetSent() bool {
	return m.resetSent.Load()
}

func (m *MockEmailSender) WelcomeSent() bool {
	return m.welcomeSent.Load()
}

func (m *MockEmailSender) ResetFlags() {
	m.verificationSent.Store(false)
	m.resetSent.Store(false)
	m.welcomeSent.Store(false)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.emailChangeTo = ""
	m.emailChangeToken = ""
}

// MockAuthRepo is an in-memory AuthRepository.
type MockAuthRepo struct {
	Users    map[string]*repository.User
	Sessions map[string]*repository.UserSession
	Tokens   map[string]*repository.UserToken
	// Linked OAuth accounts: "provider:subject" to user id.
	Identities map[string]uuid.UUID
	// Staged email changes, keyed by user id.
	pendingEmails map[uuid.UUID]string
}

func NewMockAuthRepo() *MockAuthRepo {
	return &MockAuthRepo{
		Users:         make(map[string]*repository.User),
		Sessions:      make(map[string]*repository.UserSession),
		Tokens:        make(map[string]*repository.UserToken),
		Identities:    make(map[string]uuid.UUID),
		pendingEmails: make(map[uuid.UUID]string),
	}
}

func (m *MockAuthRepo) CreateUser(_ context.Context, email, username, hashedPassword, displayName string) (*repository.User, error) {
	if _, exists := m.Users[email]; exists {
		return nil, common.ErrUserAlreadyExists
	}
	for _, u := range m.Users {
		if strings.EqualFold(u.Username, username) {
			return nil, common.ErrUsernameTaken
		}
	}
	user := &repository.User{
		ID:             uuid.New(),
		Email:          email,
		Username:       username,
		HashedPassword: hashedPassword,
		DisplayName:    displayName,
		Role:           "member",
		IsActive:       true,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}
	m.Users[email] = user
	return CloneUser(user), nil
}

func (m *MockAuthRepo) GetUserByEmail(_ context.Context, email string) (*repository.User, error) {
	user, ok := m.Users[email]
	if !ok {
		return nil, common.ErrUserNotFound
	}
	return CloneUser(user), nil
}

func (m *MockAuthRepo) GetUserByID(_ context.Context, userID uuid.UUID) (*repository.User, error) {
	for _, user := range m.Users {
		if user.ID == userID {
			return CloneUser(user), nil
		}
	}
	return nil, common.ErrUserNotFound
}

func (m *MockAuthRepo) UpdateLastLogin(_ context.Context, userID uuid.UUID) error {
	for _, user := range m.Users {
		if user.ID == userID {
			now := time.Now()
			user.LastLoginAt = &now
			return nil
		}
	}
	return common.ErrUserNotFound
}

func (m *MockAuthRepo) CreateUserSession(_ context.Context, userID uuid.UUID, hashedRefreshToken, userAgent, clientIP string, expiresAt time.Time) (*repository.UserSession, error) {
	session := &repository.UserSession{
		ID:                 uuid.New(),
		UserID:             userID,
		HashedRefreshToken: hashedRefreshToken,
		UserAgent:          &userAgent,
		ClientIP:           &clientIP,
		ExpiresAt:          expiresAt,
		CreatedAt:          time.Now(),
	}
	m.Sessions[hashedRefreshToken] = session
	return session, nil
}

func (m *MockAuthRepo) GetUserSessionByToken(_ context.Context, hashedToken string) (*repository.UserSession, error) {
	session, ok := m.Sessions[hashedToken]
	if !ok || session.ExpiresAt.Before(time.Now()) {
		return nil, common.ErrSessionNotFound
	}
	return session, nil
}

func (m *MockAuthRepo) DeleteUserSession(_ context.Context, hashedToken string) error {
	delete(m.Sessions, hashedToken)
	return nil
}

func (m *MockAuthRepo) DeleteAllUserSessions(_ context.Context, userID uuid.UUID) error {
	for token, session := range m.Sessions {
		if session.UserID == userID {
			delete(m.Sessions, token)
		}
	}
	return nil
}

func (m *MockAuthRepo) CreateUserToken(_ context.Context, userID uuid.UUID, tokenHash, tokenType string, expiresAt time.Time) error {
	m.Tokens[tokenHash] = &repository.UserToken{
		TokenHash: tokenHash,
		UserID:    userID,
		Type:      tokenType,
		ExpiresAt: expiresAt,
		CreatedAt: time.Now(),
	}
	return nil
}

func (m *MockAuthRepo) GetUserTokenByHash(_ context.Context, tokenHash, tokenType string) (*repository.UserToken, error) {
	token, ok := m.Tokens[tokenHash]
	if !ok || token.Type != tokenType || token.ExpiresAt.Before(time.Now()) {
		return nil, common.ErrInvalidToken
	}
	return token, nil
}

func (m *MockAuthRepo) DeleteUserToken(_ context.Context, tokenHash string) error {
	delete(m.Tokens, tokenHash)
	return nil
}

func (m *MockAuthRepo) VerifyEmail(_ context.Context, userID uuid.UUID) error {
	for _, user := range m.Users {
		if user.ID == userID {
			now := time.Now()
			user.EmailVerifiedAt = &now
			return nil
		}
	}
	return common.ErrUserNotFound
}

func (m *MockAuthRepo) UpdatePassword(_ context.Context, userID uuid.UUID, hashedPassword string) error {
	for _, user := range m.Users {
		if user.ID == userID {
			user.HashedPassword = hashedPassword
			return nil
		}
	}
	return common.ErrUserNotFound
}

func (m *MockAuthRepo) UpdateEmail(_ context.Context, userID uuid.UUID, email string) error {
	for oldEmail, user := range m.Users {
		if user.ID == userID {
			user.Email = email
			user.EmailVerifiedAt = nil
			delete(m.Users, oldEmail)
			m.Users[email] = user
			return nil
		}
	}
	return common.ErrUserNotFound
}

func (m *MockAuthRepo) CreateOrUpdateOAuthIdentity(_ context.Context, provider, subject string, userID uuid.UUID, _, _ *string) error {
	m.Identities[provider+":"+subject] = userID
	return nil
}

func (m *MockAuthRepo) GetUserByOAuthIdentity(ctx context.Context, provider, subject string) (*repository.User, error) {
	if id, ok := m.Identities[provider+":"+subject]; ok {
		return m.GetUserByID(ctx, id)
	}
	return nil, common.ErrUserNotFound
}

func (m *MockAuthRepo) GetUserByPhone(_ context.Context, phone string) (*repository.User, error) {
	// Mock doesn't store phone, just return not found
	_ = phone
	return nil, common.ErrUserNotFound
}

func (m *MockAuthRepo) CreateUserWithPhone(_ context.Context, phone, username string) (*repository.User, error) {
	user := &repository.User{
		ID:        uuid.New(),
		Username:  username,
		Role:      "member",
		IsActive:  true,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	// Store by a generated key since we don't track phone in mock
	m.Users["phone:"+phone] = user
	return CloneUser(user), nil
}

// NewTestAuthService bundles the mocks with a configured AuthService.
func NewTestAuthService() (*service.AuthService, *MockAuthRepo, *MockTokenManager, *MockEmailSender) {
	repo := NewMockAuthRepo()
	tokenManager := &MockTokenManager{}
	emailSender := &MockEmailSender{}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	authService := service.NewAuthService(repo, tokenManager, emailSender, logger, time.Hour)
	return authService, repo, tokenManager, emailSender
}

// CloneUser returns a deep copy of the provided user.
func CloneUser(u *repository.User) *repository.User {
	if u == nil {
		return nil
	}
	clone := *u
	return &clone
}

// WaitFor waits for a condition or times out.
func WaitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met before timeout")
}

// MustHash hashes a password for tests.
func MustHash(t *testing.T, password string) string {
	t.Helper()
	hash, err := service.HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	return hash
}

// AddUser inserts a user into the mock repo.
func AddUser(repo *MockAuthRepo, t *testing.T, email string, active bool, hashedPassword string) *repository.User {
	t.Helper()
	user := &repository.User{
		ID:             uuid.New(),
		Email:          email,
		Username:       "user",
		HashedPassword: hashedPassword,
		DisplayName:    "Test User",
		Role:           "member",
		IsActive:       active,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}
	repo.Users[email] = user
	return user
}

func (m *MockAuthRepo) ListUserSessions(_ context.Context, userID uuid.UUID) ([]repository.UserSession, error) {
	var out []repository.UserSession
	for _, session := range m.Sessions {
		if session.UserID == userID && session.ExpiresAt.After(time.Now()) {
			out = append(out, *session)
		}
	}
	// Newest first, matching the repository's ORDER BY.
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MockAuthRepo) DeleteUserSessionByID(_ context.Context, userID, sessionID uuid.UUID) error {
	for token, session := range m.Sessions {
		if session.UserID == userID && session.ID == sessionID {
			delete(m.Sessions, token)
			return nil
		}
	}
	return common.ErrSessionNotFound
}

func (m *MockAuthRepo) DeleteOtherUserSessions(_ context.Context, userID uuid.UUID, keepHashedToken string) error {
	for token, session := range m.Sessions {
		if session.UserID == userID && token != keepHashedToken {
			delete(m.Sessions, token)
		}
	}
	return nil
}

func (m *MockAuthRepo) SetPendingEmail(_ context.Context, userID uuid.UUID, email string) error {
	for _, user := range m.Users {
		if user.ID == userID {
			m.pendingEmails[userID] = email
			return nil
		}
	}
	return common.ErrUserNotFound
}

func (m *MockAuthRepo) GetPendingEmail(_ context.Context, userID uuid.UUID) (string, error) {
	for _, user := range m.Users {
		if user.ID == userID {
			return m.pendingEmails[userID], nil
		}
	}
	return "", common.ErrUserNotFound
}

// HashToken mirrors how the service hashes a refresh token before storing it.
//
// Tests that seed sessions directly have to store the hash, not the token, or
// "is this session the one making the call" compares a raw token against a
// hashed column and silently never matches.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ReclaimUnverifiedAccount covers what the mock stores: password, sessions,
// tokens and the staged email.
func (m *MockAuthRepo) ReclaimUnverifiedAccount(ctx context.Context, userID uuid.UUID) error {
	for _, user := range m.Users {
		if user.ID != userID || user.EmailVerifiedAt != nil {
			continue
		}
		now := time.Now()
		user.HashedPassword = ""
		user.EmailVerifiedAt = &now
		delete(m.pendingEmails, userID)
		for hash, token := range m.Tokens {
			if token.UserID == userID {
				delete(m.Tokens, hash)
			}
		}
		return m.DeleteAllUserSessions(ctx, userID)
	}
	return nil
}
