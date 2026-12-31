package main

// JSON trao đổi với OpsDeck (protocol 1).

const protocolVersion = 1

type Request struct {
	Protocol int               `json:"protocol"`
	Action   string            `json:"action"`
	Setting  map[string]string `json:"setting"`
	Item     struct {
		Name string `json:"name"`
		Path string `json:"path"`
	} `json:"item"`
	Params map[string]string `json:"params"`
}

type Row struct {
	Cells  []string          `json:"cells"`
	Action string            `json:"action,omitempty"`
	Params map[string]string `json:"params,omitempty"`
}

type View struct {
	Kind    string   `json:"kind"`
	Title   string   `json:"title,omitempty"`
	Columns []string `json:"columns,omitempty"`
	Rows    []Row    `json:"rows,omitempty"`
	Text    string   `json:"text,omitempty"`
	Fields  []Field  `json:"fields,omitempty"`
	Options []Option `json:"options,omitempty"`
	// Chỉ cho kind "editor": OpsDeck gọi SaveAction, gửi lại Version nguyên vẹn.
	Version    string `json:"version,omitempty"`
	SaveAction string `json:"save_action,omitempty"`
	Note       string `json:"note,omitempty"`
	// Chỉ cho kind "values": ô của setting được điền sẵn.
	Values map[string]string `json:"values,omitempty"`
	*Browse
	// Chỉ cho kind "records": dữ liệu của một nguồn trong "sources".
	Records []Record `json:"records,omitempty"`
	More    bool     `json:"more,omitempty"`
	// Chỉ cho nguồn khai "state": OpsDeck giữ hộ và gửi lại qua stdin ở lần gọi sau.
	State string `json:"state,omitempty"`
	// Lúc bắt đầu theo dõi, giây từ 1970.
	Since int64 `json:"since,omitempty"`
}

// Record là một PR, một commit, một nhánh hoặc một file. At là giây từ 1970; của nhánh là lúc thấy lần đầu.
type Record struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	State  string `json:"state,omitempty"`
	At     int64  `json:"at,omitempty"`
	By     string `json:"by,omitempty"`
	Branch string `json:"branch,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Note   string `json:"note,omitempty"`
	// Giờ commit cuối của nhánh.
	CommitAt int64 `json:"commit_at,omitempty"`
	// Action chỉ đọc chạy khi bấm vào bản ghi.
	Action string            `json:"action,omitempty"`
	Params map[string]string `json:"params,omitempty"`
}

type Field struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

type Response struct {
	OK    bool   `json:"ok"`
	View  *View  `json:"view,omitempty"`
	Error *Error `json:"error,omitempty"`
}

func badRequest(msg string) error { return &Error{Code: "bad_request", Message: msg} }

func table(title string, columns []string, rows []Row) *View {
	return &View{Kind: "table", Title: title, Columns: columns, Rows: rows}
}

func fieldsView(title string, fields ...Field) *View {
	return &View{Kind: "fields", Title: title, Fields: fields}
}

func textView(title, text string) *View {
	return &View{Kind: "text", Title: title, Text: text}
}
