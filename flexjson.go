// AltsCodex A서버(OAUTH) 응답의 숫자/문자 혼용 필드를 관용적으로 파싱하는 JSON 헬퍼.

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
