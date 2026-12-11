package identityv1

import (
	"net/http"

	"github.com/horizoonn/relay/shared/pkg/openapi/identity/v1"

	identitylimit "github.com/horizoonn/relay/identity/internal/ratelimit"
)

type browserPolicy uint8

const (
	browserNone browserPolicy = iota
	browserJSON
	browserSession
	browserManagement
	browserRead
)

type operationPolicy struct {
	scope   identitylimit.Scope
	browser browserPolicy
}

func requestPolicy(server *identityapi.Server, r *http.Request) operationPolicy {
	route, ok := server.FindPath(r.Method, r.URL)
	if !ok {
		return operationPolicy{}
	}
	return policyFor(route.Name())
}

func policyFor(operation identityapi.OperationName) operationPolicy {
	switch operation {
	case identityapi.RegisterOperation:
		return operationPolicy{
			scope:   identitylimit.RegisterIP,
			browser: browserJSON,
		}
	case identityapi.LoginOperation:
		return operationPolicy{
			scope:   identitylimit.LoginIP,
			browser: browserJSON,
		}
	case identityapi.RefreshOperation:
		return operationPolicy{
			scope:   identitylimit.RefreshIP,
			browser: browserSession,
		}
	case identityapi.RequestEmailVerificationOperation, identityapi.RequestPasswordResetOperation:
		return operationPolicy{
			scope:   identitylimit.EmailIP,
			browser: browserJSON,
		}
	case identityapi.VerifyEmailOperation, identityapi.ResetPasswordOperation:
		return operationPolicy{
			scope:   identitylimit.ActionIP,
			browser: browserJSON,
		}
	case identityapi.LogoutOperation:
		return operationPolicy{
			scope:   identitylimit.LogoutIP,
			browser: browserSession,
		}
	case identityapi.RevokeAllSessionsOperation, identityapi.RevokeSessionOperation:
		return operationPolicy{
			browser: browserManagement,
		}
	case identityapi.GetCurrentSessionOperation, identityapi.ListSessionsOperation:
		return operationPolicy{
			scope:   identitylimit.ReadUser,
			browser: browserRead,
		}
	default:
		return operationPolicy{}
	}
}
