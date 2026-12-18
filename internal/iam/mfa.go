package iam

import (
	"context"
	"errors"
	"net/http"
	"time"
)

const (
	mfaEnrollmentPurpose = "mfa-enrollment"
	mfaEnrollmentTTL     = 10 * time.Minute
)

// ErrMFAAlreadyEnabled reports an attempt to replace an active authenticator without removing it first.
var ErrMFAAlreadyEnabled = errors.New("two-factor authentication is already enabled; disable it before enrolling another authenticator")

// MFAEnrollmentRequiredError reports valid credentials of an account that has no second factor although its
// organization requires one. The ticket allows enrolling an authenticator and nothing else.
type MFAEnrollmentRequiredError struct{ Ticket string }

func (*MFAEnrollmentRequiredError) Error() string {
	return "your organization requires two-factor authentication; enroll an authenticator to continue"
}

type mfaEnrollmentTicket struct {
	Purpose string `json:"p"`
	UserID  string `json:"u"`
	Expires int64  `json:"e"`
}

func (s *Service) sealMFAEnrollment(u *User) (string, error) {
	return s.seal(mfaEnrollmentTicket{Purpose: mfaEnrollmentPurpose, UserID: u.ID, Expires: time.Now().Add(mfaEnrollmentTTL).Unix()})
}

// mfaEnrollmentUser returns the account a ticket was issued for, or "" when it is invalid or expired.
func (s *Service) mfaEnrollmentUser(token string) string {
	var t mfaEnrollmentTicket
	if !s.unseal(token, &t) || t.Purpose != mfaEnrollmentPurpose || time.Now().Unix() >= t.Expires {
		return ""
	}
	return t.UserID
}

type mfaEnrollment struct {
	Secret     string `json:"secret"`
	OTPAuthURL string `json:"otpauthUrl"`
	Issuer     string `json:"issuer"`
	Account    string `json:"account"`
}

// startMFAEnrollment stores a new TOTP secret that takes effect once confirmed.
func (s *Service) startMFAEnrollment(ctx context.Context, userID string) (*mfaEnrollment, error) {
	u, err := s.Store.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if u.MFAEnabled {
		return nil, ErrMFAAlreadyEnabled
	}
	out := &mfaEnrollment{Issuer: "Ontology-IAM", Account: firstNonEmpty(u.Email, u.Username)}
	if out.Secret, out.OTPAuthURL, err = GenerateTOTP(out.Issuer, out.Account); err != nil {
		return nil, err
	}
	if u.MFASecretEnc, err = s.Box.Encrypt([]byte(out.Secret)); err != nil {
		return nil, err
	}
	return out, s.Store.UpsertUser(ctx, u)
}

// confirmMFAEnrollment enables the second factor and returns the one-time recovery codes.
func (s *Service) confirmMFAEnrollment(ctx context.Context, userID, code, ip, ua string) ([]string, error) {
	u, err := s.Store.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if u.MFAEnabled {
		return nil, ErrMFAAlreadyEnabled
	}
	if len(u.MFASecretEnc) == 0 {
		return nil, ErrInvalidMFA
	}
	secret, err := s.Box.Decrypt(u.MFASecretEnc)
	if err != nil || !ValidateTOTP(code, string(secret)) {
		return nil, ErrInvalidMFA
	}
	plain, hashes := GenerateRecoveryCodes(6)
	u.MFAEnabled = true
	u.MFARecoveryHashes = hashes
	if err := s.Store.UpsertUser(ctx, u); err != nil {
		return nil, err
	}
	s.audit(ctx, u.OrgID, u.Username, "account.mfa_enable", "user", u.ID, "SUCCESS", ip, ua, nil)
	return plain, nil
}

func writeMFAErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrMFAAlreadyEnabled):
		writeErr(w, http.StatusConflict, "MFA_ALREADY_ENABLED", err.Error())
	case errors.Is(err, ErrInvalidMFA):
		writeErr(w, http.StatusBadRequest, "INVALID_MFA_CODE", "6-digit TOTP verification failed")
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "USER_NOT_FOUND", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "MFA_ERROR", err.Error())
	}
}

func (h *Handler) handleMFAEnroll(w http.ResponseWriter, r *http.Request) {
	out, err := h.Svc.startMFAEnrollment(r.Context(), callerFrom(r.Context()).Identity.User.ID)
	if err != nil {
		writeMFAErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) handleMFAConfirm(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	codes, err := h.Svc.confirmMFAEnrollment(r.Context(), callerFrom(r.Context()).Identity.User.ID, req.Code, clientIP(r), r.UserAgent())
	if err != nil {
		writeMFAErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mfaEnabled": true, "recoveryCodes": codes})
}

// handleMFADisable removes the second factor after the owner proved both factors again.
func (h *Handler) handleMFADisable(w http.ResponseWriter, r *http.Request) {
	userID := callerFrom(r.Context()).Identity.User.ID
	var req struct {
		Password string `json:"password"`
		MFACode  string `json:"mfaCode"`
	}
	_ = decodeJSON(r, &req) // an empty body fails the re-authentication below
	if err := h.Svc.Reauthenticate(r.Context(), userID, req.Password, req.MFACode, clientIP(r), r.UserAgent()); err != nil {
		writeReauthErr(w, err)
		return
	}
	u, err := h.Svc.Store.GetUser(r.Context(), userID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "USER_NOT_FOUND", err.Error())
		return
	}
	u.MFAEnabled = false
	u.MFASecretEnc = nil
	u.MFARecoveryHashes = nil
	if err := h.Svc.Store.UpsertUser(r.Context(), u); err != nil {
		writeErr(w, http.StatusInternalServerError, "SAVE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), u.OrgID, u.Username, "account.mfa_disable", "user", u.ID, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]any{"mfaEnabled": false})
}

type requiredMFARequest struct {
	EnrollmentTicket string `json:"enrollmentTicket"`
	Code             string `json:"code"`
}

// requiredMFAUser resolves the enrollment ticket that a sign-in returned.
func (h *Handler) requiredMFAUser(w http.ResponseWriter, r *http.Request) (string, requiredMFARequest, bool) {
	var req requiredMFARequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return "", req, false
	}
	userID := h.Svc.mfaEnrollmentUser(req.EnrollmentTicket)
	if userID == "" {
		writeErr(w, http.StatusUnauthorized, "INVALID_ENROLLMENT_TICKET", "the enrollment ticket is invalid or expired; sign in again")
		return "", req, false
	}
	return userID, req, true
}

func (h *Handler) handleRequiredMFAEnroll(w http.ResponseWriter, r *http.Request) {
	userID, _, ok := h.requiredMFAUser(w, r)
	if !ok {
		return
	}
	out, err := h.Svc.startMFAEnrollment(r.Context(), userID)
	if err != nil {
		writeMFAErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleRequiredMFAConfirm enables the second factor and completes the sign-in that required it.
func (h *Handler) handleRequiredMFAConfirm(w http.ResponseWriter, r *http.Request) {
	userID, req, ok := h.requiredMFAUser(w, r)
	if !ok {
		return
	}
	codes, err := h.Svc.confirmMFAEnrollment(r.Context(), userID, req.Code, clientIP(r), r.UserAgent())
	if err != nil {
		writeMFAErr(w, err)
		return
	}
	res, err := h.Svc.ResolveIdentity(r.Context(), userID)
	if err != nil || res.User.Status != UserStatusActive {
		writeErr(w, http.StatusForbidden, "ACCOUNT_DISABLED", "the account is not active")
		return
	}
	if _, err := h.setBrowserSessionCookie(w, r, res, ""); err != nil {
		writeErr(w, http.StatusInternalServerError, "SESSION_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mfaEnabled": true, "recoveryCodes": codes})
}
