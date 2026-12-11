package email

import (
	"net/url"

	"github.com/horizoonn/relay/identity/internal/domain"
)

func buildActionMail(origin string, job MailJob, payload mailPayload) Mail {
	path := "/verify-email"
	subject := "Confirm your Relay email"
	if payload.Purpose == string(domain.ResetPassword) {
		path = "/reset-password"
		subject = "Reset your Relay password"
	}
	link := origin + path + "#token=" + url.QueryEscape(payload.Token)
	return Mail{
		ID:        job.ID,
		CreatedAt: job.CreatedAt,
		To:        payload.Email,
		Subject:   subject,
		Body: "Open this link in Relay to continue:\r\n" + link +
			"\r\n\r\nIf you did not request this, ignore this message.\r\n",
	}
}

func buildPasswordChangedMail(job MailJob, recipient string) Mail {
	return Mail{
		ID:        job.ID,
		CreatedAt: job.CreatedAt,
		To:        recipient,
		Subject:   "Your Relay password was changed",
		Body: "Your Relay password was changed. All existing sessions were revoked.\r\n\r\n" +
			"If you did not make this change, use password recovery in Relay " +
			"and contact the administrator.\r\n",
	}
}
