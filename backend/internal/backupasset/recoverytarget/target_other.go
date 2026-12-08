//go:build !linux

package recoverytarget

// Target publication requires Linux openat2, mount identities and renameat2.
func Execute(req Request) Response {
	if !ValidateRequest(req) {
		return response(InvalidRequest)
	}
	return response(Unavailable)
}
