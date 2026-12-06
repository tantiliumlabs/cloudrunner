package otp

import (
	"time"

	"github.com/google/uuid"
)

type OTPType string

const (
	OTPTypeEmail OTPType = "email"
	OTPTypeSMS   OTPType = "sms"
	OTPTypeTOTP  OTPType = "totp"
)

type OTP struct {
	ID        uuid.UUID  `bun:"id,pk,type:uuid,default:gen_random_uuid()"`
	UserID    uuid.UUID  `bun:"user_id,type:uuid,notnull"`
	Type      OTPType    `bun:"type,notnull"`
	Code      string     `bun:"code,notnull"`
	Purpose   string     `bun:"purpose"` // login, registration, password_reset
	ExpiresAt time.Time  `bun:"expires_at,notnull"`
	UsedAt    *time.Time `bun:"used_at"`
	CreatedAt time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp"`
}

func (*OTP) TableName() string {
	return "otps"
}

func (otpEntity *OTP) IsExpired() bool {
	return time.Now().After(otpEntity.ExpiresAt)
}

func (otpEntity *OTP) IsUsed() bool {
	return otpEntity.UsedAt != nil
}
