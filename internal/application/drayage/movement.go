package drayage

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
)

var ErrInvalid = errors.New("invalid movement")

type Input struct {
	Key          uuid.UUID `json:"idempotency_key"`
	Type         string    `json:"type"`
	Container    string    `json:"container_number"`
	Observations string    `json:"observations"`
}

func (i Input) Validate() error {
	if i.Key == uuid.Nil || len(i.Container) > 64 || len(i.Observations) > 2000 {
		return ErrInvalid
	}
	switch i.Type {
	case "PORT_TO_YARD_FULL", "YARD_TO_PORT_EMPTY":
		if strings.TrimSpace(i.Container) == "" {
			return ErrInvalid
		}
	case "YARD_TO_PORT_NO_CONTAINER":
		if i.Container != "" {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	return nil
}

type Store interface {
	Execute(context.Context, []byte, string, Input) ([]byte, error)
}

type Service struct{ Store Store }

func (s Service) Execute(ctx context.Context, token []byte, action string, input Input) ([]byte, error) {
	if s.Store == nil || len(token) != 32 {
		return nil, ErrInvalid
	}
	if action == "create" {
		if err := input.Validate(); err != nil {
			return nil, err
		}
	} else if action != "list" {
		return nil, ErrInvalid
	}
	return s.Store.Execute(ctx, token, action, input)
}
