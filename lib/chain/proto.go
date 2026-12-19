package chain

// Minimal protobuf wire encoding for the handful of Cosmos messages a transaction needs. proto3
// rules apply: zero-valued scalars are omitted (newer cosmos-sdk rejects a TxRaw that does not
// re-encode to the same bytes), embedded messages and repeated elements are always written.

const (
	wireVarint = 0
	wireLen    = 2
)

func appendVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func appendTag(b []byte, field int, wire int) []byte {
	return appendVarint(b, uint64(field)<<3|uint64(wire))
}

// appendLen always writes the field (embedded messages, repeated elements).
func appendLen(b []byte, field int, v []byte) []byte {
	b = appendTag(b, field, wireLen)
	b = appendVarint(b, uint64(len(v)))
	return append(b, v...)
}

// appendBytes and appendString omit empty values, as proto3 does for singular scalars.
func appendBytes(b []byte, field int, v []byte) []byte {
	if len(v) == 0 {
		return b
	}
	return appendLen(b, field, v)
}

func appendString(b []byte, field int, v string) []byte {
	if v == "" {
		return b
	}
	return appendLen(b, field, []byte(v))
}

func appendUint(b []byte, field int, v uint64) []byte {
	if v == 0 {
		return b
	}
	b = appendTag(b, field, wireVarint)
	return appendVarint(b, v)
}

// Coin is cosmos.base.v1beta1.Coin.
type Coin struct {
	Denom  string `json:"denom"`
	Amount string `json:"amount"`
}

func encodeCoin(c Coin) []byte {
	var b []byte
	b = appendString(b, 1, c.Denom)
	return appendString(b, 2, c.Amount)
}

func encodeAny(typeURL string, value []byte) []byte {
	var b []byte
	b = appendString(b, 1, typeURL)
	return appendBytes(b, 2, value)
}

const (
	typeURLExecute = "/cosmwasm.wasm.v1.MsgExecuteContract"
	typeURLPubKey  = "/cosmos.crypto.secp256k1.PubKey"
	signModeDirect = 1
)

// cosmwasm.wasm.v1.MsgExecuteContract { sender=1, contract=2, msg=3, funds=5 }
func encodeMsgExecute(sender, contract string, msg []byte, funds []Coin) []byte {
	var b []byte
	b = appendString(b, 1, sender)
	b = appendString(b, 2, contract)
	b = appendBytes(b, 3, msg)
	for _, c := range funds {
		b = appendLen(b, 5, encodeCoin(c))
	}
	return b
}

// cosmos.tx.v1beta1.TxBody { messages=1 }
func encodeTxBody(anyMsgs ...[]byte) []byte {
	var b []byte
	for _, m := range anyMsgs {
		b = appendLen(b, 1, m)
	}
	return b
}

// AuthInfo { signer_infos=1, fee=2 }; SignerInfo { public_key=1, mode_info=2, sequence=3 };
// ModeInfo { single=1 { mode=1 } }; Fee { amount=1, gas_limit=2, payer=3, granter=4 }
// A granter, when set, pays the fee from a fee grant it made to the signer (cosmos.feegrant).
func encodeAuthInfo(pubKey []byte, sequence uint64, fee []Coin, gasLimit uint64, granter string) []byte {
	var pk []byte
	pk = appendBytes(pk, 1, pubKey)
	var single []byte
	single = appendUint(single, 1, signModeDirect)
	var mode []byte
	mode = appendLen(mode, 1, single)
	var si []byte
	si = appendLen(si, 1, encodeAny(typeURLPubKey, pk))
	si = appendLen(si, 2, mode)
	si = appendUint(si, 3, sequence)
	var f []byte
	for _, c := range fee {
		f = appendLen(f, 1, encodeCoin(c))
	}
	f = appendUint(f, 2, gasLimit)
	if granter != "" {
		f = appendString(f, 4, granter)
	}
	var b []byte
	b = appendLen(b, 1, si)
	return appendLen(b, 2, f)
}

// SignDoc { body_bytes=1, auth_info_bytes=2, chain_id=3, account_number=4 }
func encodeSignDoc(body, authInfo []byte, chainID string, accountNumber uint64) []byte {
	var b []byte
	b = appendBytes(b, 1, body)
	b = appendBytes(b, 2, authInfo)
	b = appendString(b, 3, chainID)
	return appendUint(b, 4, accountNumber)
}

// TxRaw { body_bytes=1, auth_info_bytes=2, signatures=3 }
func encodeTxRaw(body, authInfo, sig []byte) []byte {
	var b []byte
	b = appendBytes(b, 1, body)
	b = appendBytes(b, 2, authInfo)
	return appendLen(b, 3, sig)
}
