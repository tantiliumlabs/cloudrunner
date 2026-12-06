package otp

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"image/png"
	"math/big"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/otp"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/pquerna/otp/totp"
)

type OTPService struct {
	issuer string
	repo   ports.OTPRepository
}

func NewOTPService(issuer string, repo ports.OTPRepository) ports.OTPService {
	return &OTPService{
		issuer: issuer,
		repo:   repo,
	}
}

func (service *OTPService) GenerateTOTP(ctx context.Context, secret string) (string, error) {
	return totp.GenerateCode(secret, time.Now())
}

func (service *OTPService) ValidateTOTP(ctx context.Context, secret, code string) (bool, error) {
	return totp.Validate(code, secret), nil
}

func (service *OTPService) GenerateSecret(ctx context.Context) (string, error) {
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      service.issuer,
		AccountName: "",
	})
	if err != nil {
		return "", err
	}
	return key.Secret(), nil
}

func (service *OTPService) GenerateEmailOTP(ctx context.Context, userID uuid.UUID) (string, error) {
	// Generate 6-digit code
	maxOTPValue := big.NewInt(999999)
	randomNumber, err := rand.Int(rand.Reader, maxOTPValue)
	if err != nil {
		return "", err
	}
	code := fmt.Sprintf("%06d", randomNumber.Int64())

	// Store in database
	otpEntity := &otp.OTP{
		UserID:    userID,
		Type:      otp.OTPTypeEmail,
		Code:      code,
		Purpose:   "email_verification",
		ExpiresAt: time.Now().Add(10 * time.Minute),
	}

	if err := service.repo.Create(ctx, otpEntity); err != nil {
		return "", err
	}

	return code, nil
}

func (service *OTPService) ValidateEmailOTP(ctx context.Context, userID uuid.UUID, code string) (bool, error) {
	otpEntity, err := service.repo.GetByCode(ctx, userID, code)
	if err != nil {
		return false, err
	}

	if otpEntity.IsExpired() || otpEntity.IsUsed() {
		return false, nil
	}

	// Mark as used
	if err := service.repo.MarkAsUsed(ctx, otpEntity.ID); err != nil {
		return false, err
	}

	return true, nil
}

func (service *OTPService) GenerateQRCode(ctx context.Context, secret, email string) ([]byte, error) {
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      service.issuer,
		AccountName: email,
		Secret:      []byte(secret),
	})
	if err != nil {
		return nil, err
	}

	// Generate QR code image
	qrImage, err := key.Image(256, 256)
	if err != nil {
		return nil, err
	}

	// Convert image to PNG bytes
	var pngBuffer bytes.Buffer
	if err := png.Encode(&pngBuffer, qrImage); err != nil {
		return nil, err
	}

	return pngBuffer.Bytes(), nil
}
