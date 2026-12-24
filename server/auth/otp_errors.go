package auth

import (
	"errors"
	"github.com/pebble/pebble/core"
	"pebble/server/auth/challenge"
)

var (
	errAlreadyRegistered    = errors.New("该身份已注册，请登录")
	errAccountMissing       = errors.New("该身份尚未注册")
	errMethodDisabled       = errors.New("登录方式已关闭")
	errRegistrationDisabled = errors.New("暂未开放注册")
	errAlreadyLinked        = errors.New("该身份已绑定")
)

func otpFailure(re *core.RequestEvent, err error) error {
	switch {
	case errors.Is(err, challenge.ErrExpired):
		return fail(re, 400, "OTP_EXPIRED", "验证码已过期，请重新获取")
	case errors.Is(err, challenge.ErrUsed):
		return fail(re, 400, "OTP_ALREADY_USED", "验证码已使用")
	case errors.Is(err, challenge.ErrAttempts):
		return fail(re, 429, "OTP_ATTEMPTS_EXCEEDED", "验证码尝试次数已达上限")
	case errors.Is(err, challenge.ErrInvalidProof):
		return fail(re, 400, "OTP_INVALID", "验证码错误")
	case errors.Is(err, errAlreadyRegistered):
		return fail(re, 409, "ALREADY_REGISTERED", errAlreadyRegistered.Error())
	case errors.Is(err, errAlreadyLinked):
		return fail(re, 409, "IDENTITY_ALREADY_LINKED", errAlreadyLinked.Error())
	case errors.Is(err, errAccountMissing):
		return fail(re, 404, "ACCOUNT_NOT_FOUND", errAccountMissing.Error())
	case errors.Is(err, errRegistrationDisabled):
		return fail(re, 403, "REGISTRATION_DISABLED", errRegistrationDisabled.Error())
	case errors.Is(err, errMethodDisabled):
		return fail(re, 403, "METHOD_DISABLED", errMethodDisabled.Error())
	default:
		return fail(re, 400, "VERIFICATION_FAILED", "账号当前无法完成此操作")
	}
}
