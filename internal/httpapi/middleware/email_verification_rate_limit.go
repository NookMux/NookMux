package middleware

import "github.com/gin-gonic/gin"

const (
	EmailVerificationRateLimitMark = "EV"
	EmailVerificationMaxRequests   = 2  // 窗口内每个客户端地址最多发出的请求数
	EmailVerificationDuration      = 30 // 窗口长度（秒）
)

// EmailVerificationRateLimit 按客户端 IP 限制邮箱验证码的发送请求：窗口内每个地址最多
// EmailVerificationMaxRequests 次。判定、超限回应与 Redis 出错时的回应和同包其它 IP 级限流器相同。
func EmailVerificationRateLimit() gin.HandlerFunc {
	return rateLimitFactory(EmailVerificationMaxRequests, EmailVerificationDuration, EmailVerificationRateLimitMark)
}
