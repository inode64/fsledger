package notify

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"strings"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
)

// RefusedRecipients asks the relay of an email notifier whether it takes the sender and each recipient, and
// returns the refused addresses with their SMTP code. The session ends before DATA, so nothing is sent. An
// error means that the relay did not answer about every address.
func (sender *Sender) RefusedRecipients(ctx context.Context, notifier config.Notifier) ([]string, error) {
	client, err := sender.emailClient(notifier)
	if err != nil {
		return nil, err
	}

	message, err := addressedEmail(notifier)
	if err != nil {
		return nil, err
	}

	from, err := message.GetSender(false)
	if err != nil {
		return nil, fault.New("invalid email sender")
	}

	recipients, err := message.GetRecipients()
	if err != nil {
		return nil, fault.New("invalid email recipients")
	}

	session, err := client.DialToSMTPClientWithContext(ctx)
	if err != nil {
		return nil, emailDeliveryError(err)
	}

	defer func() { closeEmailSession(session, client.CloseWithSMTPClient(session)) }()

	refused, err := refusal(from, session.Mail(from))
	if err != nil {
		return nil, err
	}

	if refused != "" {
		// A relay that refuses the sender answers nothing about the recipients.
		return []string{refused}, nil
	}

	var result []string

	for _, recipient := range recipients {
		refused, err = refusal(recipient, session.Rcpt(recipient))
		if err != nil {
			return result, err
		}

		if refused != "" {
			result = append(result, refused)
		}
	}

	return result, nil
}

// refusal separates the relay's answer about an address from a failure to get one.
func refusal(address string, err error) (string, error) {
	if reply, answered := errors.AsType[*textproto.Error](err); answered {
		return fmt.Sprintf("%s (%d)", strings.Trim(address, "<>"), reply.Code), nil
	}

	return "", emailDeliveryError(err)
}
