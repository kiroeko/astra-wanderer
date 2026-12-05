package combat

import "google.golang.org/protobuf/proto"

func ElementFromName(name string) AttackElement {
	switch name {
	case "ice":
		return AttackElement_ATTACK_ELEMENT_ICE
	case "fire":
		return AttackElement_ATTACK_ELEMENT_FIRE
	case "lightning":
		return AttackElement_ATTACK_ELEMENT_LIGHTNING
	case "wind":
		return AttackElement_ATTACK_ELEMENT_WIND
	default:
		return AttackElement_ATTACK_ELEMENT_UNSPECIFIED
	}
}

func (e AttackElement) Valid() bool {
	_, known := AttackElement_name[int32(e)]
	return known
}

func EncodeHit(element AttackElement, action uint32, targets ...*HitTarget) []byte {
	body, _ := proto.Marshal(&HitDetails{Element: element, Action: action, AdditionalTargets: targets})
	return body
}
