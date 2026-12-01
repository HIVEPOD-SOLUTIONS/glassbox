package chain

// Exported only so lib/chain/interop (a separate module) can check the revoke message against the
// official types; nothing in the services uses them.
const RevokeFeeTypeURLForTest = typeURLRevokeAllowance

func EncodeRevokeFeeForTest(granter, grantee string) []byte {
	return encodeMsgRevokeAllowance(granter, grantee)
}
