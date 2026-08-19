// AltsCodex A서버(OAUTH) 응답에서 타입·모양이 경로마다 달라지는 필드를 관용적으로 파싱하는 JSON 헬퍼.

package sdk

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// flexString은 JSON 문자열과 JSON 숫자를 모두 문자열로 받아내는 관용 타입이다.
// A서버는 같은 필드를 처리 경로에 따라 다른 타입으로 내려주기 때문에 필요하다.
//
//   - 공통 응답 봉투의 code 는 항상 숫자다 (util.process.ts return_init_data).
//   - get_token 의 data[0].id 는 신규 발급 경로에서 JS number(handleId)로,
//     기발급 경로에서는 TypeORM 이 MySQL bigint 컬럼을 string 으로 직렬화해 내려온다
//     (entities/repository/oauthmeta.repository.ts GenToken_code).
type flexString string

// UnmarshalJSON은 string·number·null 을 모두 허용한다. 숫자는 float64 를 거치지 않고
// 원본 표기를 그대로 보존하는데, 19자리 handleId 가 정밀도를 잃으면 안 되기 때문이다.
func (f *flexString) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		*f = ""
		return nil
	}

	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}

	var n json.Number
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return fmt.Errorf("expected string or number, got %s", trimmed)
	}
	*f = flexString(n.String())
	return nil
}

// String은 파싱된 원본 표기를 반환한다.
func (f flexString) String() string { return string(f) }

// authorizeMessage는 authorize 응답의 message 필드를 관용 파싱한다.
// A서버는 이 한 필드에 세 가지 모양을 섞어 내려준다.
//
//   - string — 실패 사유. 예: "만료된 토큰" (oauth_meta.controller.ts 의 JWT 만료 분기).
//   - object — 성공 시 슬롯 처리 결과가 그대로 실린다.
//     {res, status_code, status_msg, account_num, transfer_count, created_at}
//     (repository Authorize 의 result_process 를 컨트롤러가 message 에 그대로 넣는다).
//   - false  — 리포지토리 검증 실패(res_obj[0] = false)가 컨트롤러의 성공 분기로
//     새어 들어간 경우. 이때도 success 는 true 로 나간다.
type authorizeMessage struct {
	// Text는 message 가 문자열로 왔을 때의 원문이다.
	Text string
	// OK는 객체의 res, 또는 message 자체가 boolean 일 때의 값이다. 없으면 nil.
	OK *bool
	// StatusCode·StatusMsg는 객체로 왔을 때의 status_code(11·15·22)·status_msg 다.
	StatusCode flexString
	StatusMsg  string
}

// UnmarshalJSON은 string·object·bool·null 을 모두 받아낸다. 예상 밖의 모양이 와도
// 실패시키지 않는데, message 파싱 실패로 로그인 전체가 막히는 편이 훨씬 나쁘기 때문이다.
func (m *authorizeMessage) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		*m = authorizeMessage{}
		return nil
	}

	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*m = authorizeMessage{Text: s}
	case 't', 'f':
		var b bool
		if err := json.Unmarshal(trimmed, &b); err != nil {
			return err
		}
		*m = authorizeMessage{OK: &b}
	case '{':
		var obj struct {
			Res        *bool      `json:"res"`
			StatusCode flexString `json:"status_code"`
			StatusMsg  string     `json:"status_msg"`
		}
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return err
		}
		*m = authorizeMessage{OK: obj.Res, StatusCode: obj.StatusCode, StatusMsg: obj.StatusMsg}
	default:
		*m = authorizeMessage{Text: string(trimmed)}
	}

	return nil
}

// Reason은 오류 메시지에 실을, 사람이 읽을 사유를 고른다.
func (m authorizeMessage) Reason() string {
	if m.StatusMsg != "" {
		return m.StatusMsg
	}
	return m.Text
}
