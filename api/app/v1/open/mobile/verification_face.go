package mobile

import "api-server/util/verificationmaterial"

func normalizeVerificationFace(data []byte) ([]byte, error) {
	return verificationmaterial.NormalizeFace(data)
}
