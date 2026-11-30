package api

type StatusMessageResponse struct {
	Msg string `json:"msg"`
	// Warn is a reply key naming a warning the save carries; the entry is
	// saved all the same.
	Warn   string `json:"warn,omitempty"`
	Status int    `json:"status"`
}

type StatusMessageIDResponse struct {
	Msg  string `json:"msg"`
	Warn string `json:"warn,omitempty"`
	// Count is the number of entries a port range added, the first one's id
	// being ID; absent for a single entry.
	Count  int `json:"count,omitempty"`
	ID     int `json:"id"`
	Status int `json:"status"`
}

type StatusNonceResponse struct {
	Status int    `json:"status"`
	Msg    string `json:"msg"`
	Nonce  string `json:"nonce,omitempty"`
}

type StatusNonceBitsResponse struct {
	Status int    `json:"status"`
	Msg    string `json:"msg"`
	Nonce  string `json:"nonce,omitempty"`
	Bits   int    `json:"bits"`
}

type StatusNonceCertResponse struct {
	Status int    `json:"status"`
	Msg    string `json:"msg"`
	Nonce  string `json:"nonce,omitempty"`
	Cert   string `json:"cert,omitempty"`
}

type StatusNonceTimestampResponse struct {
	Status    int    `json:"status"`
	Msg       string `json:"msg"`
	Nonce     string `json:"nonce,omitempty"`
	Timestamp int64  `json:"timestamp"`
}

type AuthKeyResponse struct {
	Status       int    `json:"status"`
	CryptAuthKey string `json:"crypt_auth_key,omitempty"`
	CryptType    string `json:"crypt_type,omitempty"`
}

type TimeResponse struct {
	Time int64 `json:"time"`
}

type CertResponse struct {
	Status int    `json:"status"`
	Cert   string `json:"cert,omitempty"`
}

type CodeResponse struct {
	Code int `json:"code"`
}

type CodeDataResponse struct {
	Code int `json:"code"`
	Data any `json:"data,omitempty"`
}

type CodeRTTResponse struct {
	Code int `json:"code"`
	RTT  int `json:"rtt"`
}

type TableResponse struct {
	Rows  any `json:"rows"`
	Total int `json:"total"`
}

type ClientListResponse struct {
	Rows       any    `json:"rows"`
	Total      int    `json:"total"`
	IP         string `json:"ip"`
	Addr       string `json:"addr"`
	BridgeType string `json:"bridgeType"`
	BridgePort int    `json:"bridgePort"`
	// Traffic is the server-wide forwarded traffic, for administrators.
	Traffic *GlobalTrafficPayload `json:"traffic,omitempty"`
}

// GlobalTrafficPayload is the traffic forwarded by the whole server: In from
// visitors to clients and Out back, in bytes and bytes per second, and the
// global rate limit in bytes per second, 0 for none.
type GlobalTrafficPayload struct {
	In     int64 `json:"in"`
	Out    int64 `json:"out"`
	InBps  int64 `json:"inBps"`
	OutBps int64 `json:"outBps"`
	Limit  int64 `json:"limit"`
}
