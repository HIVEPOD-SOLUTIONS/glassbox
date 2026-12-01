package lib_test

// More vectors for contracts/ (appended to chain-vectors.json as new sections, so the earlier
// sections stay byte-identical):
//
//   - "settings": the treasury messages that change what used to be fixed at instantiate
//     (pausers, reserve, delays, ME ID policy) and the MigrateMsg.
//   - "me_id": request and response bytes of the ME Hub's DID query (metaearth.did.Query/Did),
//     produced by the real protobuf library from the published proto definitions, which the
//     treasury's hand-written encoder and parser are tested against.

import (
	"encoding/hex"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"glassbox/lib/chain"
)

type cvSettings struct {
	Addresses struct {
		NewPauser  string `json:"new_pauser"`
		NewReserve string `json:"new_reserve"`
	} `json:"addresses"`
	Treasury map[string]string `json:"treasury"`
	Migrate  string            `json:"migrate_msg"`
}

type cvMeIDCase struct {
	Name        string `json:"name"`
	Address     string `json:"address"`      // the recipient asked about
	MinKYC      uint8  `json:"min_kyc"`      // the policy the case is judged under
	QueryHex    string `json:"query_hex"`    // protobuf QueryDid{address}
	ResponseHex string `json:"response_hex"` // protobuf QueryDidResponse as the real library wrote it
	Expect      string `json:"expect"`       // ok | not_active | kyc_too_low | address_mismatch | not_found
	Note        string `json:"note,omitempty"`
}

type cvMeID struct {
	Path     string       `json:"path"`
	Source   string       `json:"source"`
	Proto    string       `json:"proto"`
	Verified string       `json:"verified"`
	Cases    []cvMeIDCase `json:"cases"`
}

const didProto = `package metaearth.did;
service Query { rpc Did(QueryDid) returns (QueryDidResponse) { option (google.api.http).get = "/metaearth/did/did"; } }
message QueryDid { string address = 1; }
message QueryDidResponse { DidInfo info = 1; }
message DidInfo { string did = 1; string address = 2; string pubkey = 3; DidStatus status = 4; string regionId = 5; KycLevel kycLevel = 6; string sub_account = 7; }
enum KycLevel { KYC_LEVEL_NONE = 0; KYC_LEVEL_ONE = 1; KYC_LEVEL_TWO = 2; KYC_LEVEL_THREE = 3; KYC_LEVEL_FOUR = 4; KYC_LEVEL_FIVE = 5; }
enum DidStatus { DID_STATUS_INACTIVE = 0; DID_STATUS_ACTIVE = 1; }`

// didDescriptors builds the proto above as protobuf descriptors (the same field numbers, types
// and enum values), so the bytes come from the real protobuf runtime and not from our own encoder.
func didDescriptors(t *testing.T) (queryDid, queryResp, didInfo protoreflect.MessageDescriptor) {
	t.Helper()
	str, msgT, enumT := descriptorpb.FieldDescriptorProto_TYPE_STRING, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE, descriptorpb.FieldDescriptorProto_TYPE_ENUM
	opt := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()
	f := func(name string, num int32, typ descriptorpb.FieldDescriptorProto_Type, typeName string) *descriptorpb.FieldDescriptorProto {
		fd := &descriptorpb.FieldDescriptorProto{Name: proto.String(name), Number: proto.Int32(num), Label: opt, Type: typ.Enum()}
		if typeName != "" {
			fd.TypeName = proto.String(typeName)
		}
		return fd
	}
	enumVals := func(names ...string) []*descriptorpb.EnumValueDescriptorProto {
		var out []*descriptorpb.EnumValueDescriptorProto
		for i, n := range names {
			out = append(out, &descriptorpb.EnumValueDescriptorProto{Name: proto.String(n), Number: proto.Int32(int32(i))})
		}
		return out
	}
	fdp := &descriptorpb.FileDescriptorProto{
		Name: proto.String("metaearth/did/did.proto"), Package: proto.String("metaearth.did"), Syntax: proto.String("proto3"),
		EnumType: []*descriptorpb.EnumDescriptorProto{
			{Name: proto.String("KycLevel"), Value: enumVals("KYC_LEVEL_NONE", "KYC_LEVEL_ONE", "KYC_LEVEL_TWO", "KYC_LEVEL_THREE", "KYC_LEVEL_FOUR", "KYC_LEVEL_FIVE")},
			{Name: proto.String("DidStatus"), Value: enumVals("DID_STATUS_INACTIVE", "DID_STATUS_ACTIVE")},
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("QueryDid"), Field: []*descriptorpb.FieldDescriptorProto{f("address", 1, str, "")}},
			{Name: proto.String("QueryDidResponse"), Field: []*descriptorpb.FieldDescriptorProto{f("info", 1, msgT, ".metaearth.did.DidInfo")}},
			{Name: proto.String("DidInfo"), Field: []*descriptorpb.FieldDescriptorProto{
				f("did", 1, str, ""), f("address", 2, str, ""), f("pubkey", 3, str, ""), f("status", 4, enumT, ".metaearth.did.DidStatus"),
				f("regionId", 5, str, ""), f("kycLevel", 6, enumT, ".metaearth.did.KycLevel"), f("sub_account", 7, str, "")}},
		},
	}
	fd, err := protodesc.NewFile(fdp, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := fd.Messages()
	return m.ByName("QueryDid"), m.ByName("QueryDidResponse"), m.ByName("DidInfo")
}

func pbVarintField(num int, v uint64) []byte {
	out := protoTag(num, 0)
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	return append(out, byte(v))
}

func protoTag(num, wire int) []byte { return []byte{byte(num<<3 | wire)} } // field numbers below 16 only

func buildMeIDVectors(t *testing.T, recipient, other string) cvMeID {
	t.Helper()
	qd, qr, di := didDescriptors(t)
	marshal := func(m proto.Message) []byte {
		b, err := proto.MarshalOptions{Deterministic: true}.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	query := func(addr string) []byte {
		m := dynamicpb.NewMessage(qd)
		m.Set(qd.Fields().ByName("address"), protoreflect.ValueOfString(addr))
		return marshal(m)
	}
	info := func(addr string, status, kyc int32, unknown []byte) *dynamicpb.Message {
		m := dynamicpb.NewMessage(di)
		set := func(n string, v protoreflect.Value) { m.Set(di.Fields().ByName(protoreflect.Name(n)), v) }
		set("did", protoreflect.ValueOfString("did:me:"+addr[len(addr)-8:]))
		set("address", protoreflect.ValueOfString(addr))
		set("pubkey", protoreflect.ValueOfString("A7gLq2pubkeybase64"))
		set("status", protoreflect.ValueOfEnum(protoreflect.EnumNumber(status)))
		set("regionId", protoreflect.ValueOfString("region-1"))
		set("kycLevel", protoreflect.ValueOfEnum(protoreflect.EnumNumber(kyc)))
		set("sub_account", protoreflect.ValueOfString("sub-1"))
		if unknown != nil {
			m.SetUnknown(unknown)
		}
		return m
	}
	response := func(inf *dynamicpb.Message, unknown []byte) []byte {
		m := dynamicpb.NewMessage(qr)
		if inf != nil {
			m.Set(qr.Fields().ByName("info"), protoreflect.ValueOfMessage(inf))
		}
		if unknown != nil {
			m.SetUnknown(unknown)
		}
		return marshal(m)
	}
	qhex := hex.EncodeToString(query(recipient))
	mk := func(name string, min uint8, resp []byte, expect, note string) cvMeIDCase {
		return cvMeIDCase{Name: name, Address: recipient, MinKYC: min, QueryHex: qhex, ResponseHex: hex.EncodeToString(resp), Expect: expect, Note: note}
	}
	var unk []byte
	unk = append(unk, pbVarintField(15, 4242)...)
	unk = append(unk, append(protoTag(14, 2), append([]byte{6}, []byte("future")...)...)...)
	var unkResp []byte
	unkResp = append(unkResp, pbVarintField(9, 7)...)

	cases := []cvMeIDCase{
		mk("active_kyc1_min1", 1, response(info(recipient, 1, 1, nil), nil), "ok", ""),
		mk("active_kyc3_min1", 1, response(info(recipient, 1, 3, nil), nil), "ok", ""),
		mk("active_kyc5_min5_exactly_at_minimum", 5, response(info(recipient, 1, 5, nil), nil), "ok", ""),
		mk("active_kyc2_min3", 3, response(info(recipient, 1, 2, nil), nil), "kyc_too_low", ""),
		mk("active_kyc_none_min0", 0, response(info(recipient, 1, 0, nil), nil), "ok", "KYC_LEVEL_NONE is the proto3 default, so the field is absent on the wire"),
		mk("inactive_kyc5_min1", 1, response(info(recipient, 0, 5, nil), nil), "not_active", "DID_STATUS_INACTIVE is the default, so the status field is absent on the wire"),
		mk("other_address_active_kyc5", 1, response(info(other, 1, 5, nil), nil), "address_mismatch", ""),
		mk("unknown_fields_in_both_messages", 1, response(info(recipient, 1, 2, unk), unkResp), "ok", "fields a newer Hub might add"),
		mk("empty_response_no_info", 1, response(nil, nil), "not_found", "QueryDidResponse{} marshals to zero bytes"),
		mk("empty_info_message", 1, response(dynamicpb.NewMessage(di), nil), "address_mismatch", "DidInfo{} is present but empty"),
	}
	return cvMeID{Path: "/metaearth.did.Query/Did", Proto: didProto, Cases: cases,
		Source:   "github.com/openmetaearth/me-hub proto/metaearth/did/query.proto and did.proto, retrieved 2026-11-27",
		Verified: "against the published proto only, with the Go protobuf runtime; NOT against the live ME Hub (no contract has called this query there)"}
}

func buildSettingsVectors(t *testing.T, newPauser, newReserve string) cvSettings {
	t.Helper()
	m := func(b []byte, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var s cvSettings
	s.Addresses.NewPauser, s.Addresses.NewReserve = newPauser, newReserve
	s.Migrate = string(chain.MigrateMsgBytes())
	s.Treasury = map[string]string{
		"update_pausers":               m(chain.TreasuryUpdatePausersMsg([]string{newPauser}, []string{})),
		"update_pausers_remove":        m(chain.TreasuryUpdatePausersMsg(nil, []string{newPauser})),
		"propose_reserve":              m(chain.ProposeReserveMsg(newReserve)),
		"apply_reserve":                m(chain.ApplyReserveMsg()),
		"cancel_reserve":               m(chain.CancelReserveMsg()),
		"propose_delays_shorter":       m(chain.ProposeDelaysMsg(3600, 7*86400)),
		"propose_delays_longer":        m(chain.ProposeDelaysMsg(2*86400, 14*86400)),
		"apply_delays":                 m(chain.ApplyDelaysMsg()),
		"cancel_delays":                m(chain.CancelDelaysMsg()),
		"propose_me_id_policy":         m(chain.ProposeMeIDPolicyMsg(true, 2)),
		"propose_me_id_policy_off":     m(chain.ProposeMeIDPolicyMsg(false, 1)),
		"propose_me_id_policy_regions": m(chain.ProposeMeIDPolicyRegionsMsg(true, 1, []string{"me_earth", "kenya"})),
		"apply_me_id_policy":           m(chain.ApplyMeIDPolicyMsg()),
		"cancel_me_id_policy":          m(chain.CancelMeIDPolicyMsg()),
	}
	return s
}
