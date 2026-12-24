package notify

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"

	mail "github.com/wneessen/go-mail"

	"github.com/inode64/fsledger/internal/fault"
)

// errRecipientRejected is a permanent refusal: no retry delivers the message while the address stays configured.
var errRecipientRejected = errors.New(
	"email delivery failed: the SMTP server rejected a recipient; check the addresses in to",
)

// firstPermanentReply starts the SMTP replies that a later attempt does not change (RFC 5321, section 4.2.1).
const firstPermanentReply = 500

// emailDeliveryError identifies actionable transport failures without exposing
// server responses, credentials, addresses or certificate contents in durable errors.
func emailDeliveryError(err error) error {
	if err == nil {
		return nil
	}

	var (
		hostname    x509.HostnameError
		certificate *tls.CertificateVerificationError
		network     net.Error
	)

	switch {
	case errors.As(err, &hostname):
		return fault.New("email delivery failed: TLS certificate hostname mismatch; check tls_server_name")
	case errors.As(err, &certificate):
		return fault.New("email delivery failed: TLS certificate verification failed")
	case errors.Is(err, context.Canceled):
		return fault.New("email delivery failed: operation cancelled")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return fault.New("email delivery failed: transport timeout")
	}

	// The whole message is refused with one of its recipients: the others get nothing either.
	rejected, found := errors.AsType[*mail.SendError](err)
	if found && rejected.Reason == mail.ErrSMTPRcptTo {
		switch code := rejected.ErrorCode(); {
		case code >= firstPermanentReply:
			return errRecipientRejected
		case code != 0:
			return fault.New("email delivery failed: the SMTP server refused a recipient for now")
		}
	}

	// go-mail has no typed error for missing STARTTLS. Match only its
	// complete fixed message; all other errors keep the sanitized fallback.
	const missingSTARTTLS = `STARTTLS mode set to: "TLSMandatory", but target host does not support STARTTLS`
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		if cause.Error() == missingSTARTTLS {
			return fault.New("email delivery failed: SMTP server does not support required STARTTLS")
		}
	}

	return fault.New("email delivery failed")
}
