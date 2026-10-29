package forgejo

import "time"

type User struct {
	ID         int64  `json:"id"`
	Login      string `json:"login"`
	IsAdmin    bool   `json:"is_admin"`
	Visibility string `json:"visibility"`
}

type Permissions struct {
	Admin bool `json:"admin"`
	Push  bool `json:"push"`
	Pull  bool `json:"pull"`
}

type Repository struct {
	ID            int64        `json:"id"`
	Name          string       `json:"name"`
	FullName      string       `json:"full_name"`
	HTMLURL       string       `json:"html_url"`
	DefaultBranch string       `json:"default_branch"`
	Owner         User         `json:"owner"`
	Private       bool         `json:"private"`
	Internal      bool         `json:"internal"`
	Permissions   *Permissions `json:"permissions"`
}

func (r Repository) Public() bool {
	return !r.Private && !r.Internal && r.Owner.Visibility == "public"
}

type Issue struct {
	Number      int64     `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	User        User      `json:"user"`
	HTMLURL     string    `json:"html_url"`
	CreatedAt   time.Time `json:"created_at"`
	PullRequest *struct{} `json:"pull_request"`
}

func (i Issue) IsPull() bool {
	return i.PullRequest != nil
}

type Comment struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	User      User      `json:"user"`
	HTMLURL   string    `json:"html_url"`
	CreatedAt time.Time `json:"created_at"`
}

type PullRequest struct {
	Number       int64  `json:"number"`
	Title        string `json:"title"`
	Body         string `json:"body"`
	User         User   `json:"user"`
	State        string `json:"state"`
	Draft        bool   `json:"draft"`
	Merged       bool   `json:"merged"`
	Mergeable    bool   `json:"mergeable"`
	MergeBase    string `json:"merge_base"`
	Base         Branch `json:"base"`
	Head         Branch `json:"head"`
	Additions    int64  `json:"additions"`
	Deletions    int64  `json:"deletions"`
	ChangedFiles int64  `json:"changed_files"`
}

type Branch struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

type RepoBranch struct {
	Name   string    `json:"name"`
	Commit CommitRef `json:"commit"`
}

type CommitRef struct {
	ID string `json:"id"`
}

type TreeEntry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

type ChangedFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Status           string `json:"status"`
	Additions        int64  `json:"additions"`
	Deletions        int64  `json:"deletions"`
}

const (
	pendingReview   = "PENDING"
	requestedReview = "REQUEST_REVIEW"
	commentReview   = "COMMENT"
	approvedReview  = "APPROVED"
	changesReview   = "REQUEST_CHANGES"
)

type Review struct {
	ID            int64     `json:"id"`
	User          User      `json:"user"`
	State         string    `json:"state"`
	Body          string    `json:"body"`
	CommitID      string    `json:"commit_id"`
	Official      bool      `json:"official"`
	Dismissed     bool      `json:"dismissed"`
	CommentsCount int64     `json:"comments_count"`
	SubmittedAt   time.Time `json:"submitted_at"`
	HTMLURL       string    `json:"html_url"`
}

func (r Review) pending() bool {
	return r.State == pendingReview
}

func (r Review) Submitted() bool {
	return !r.pending() && !r.Requested()
}

func (r Review) Requested() bool {
	return r.State == requestedReview
}

func (r Review) Decisive() bool {
	return r.State == approvedReview || r.State == changesReview
}

func (r Review) By(u User) bool {
	return u.ID != 0 && r.User.ID == u.ID
}

func (r Review) Publishes(n NewReview) bool {
	return r.Submitted() && r.CommitID == n.CommitID && r.Body == n.Body
}

type ReviewComment struct {
	ID               int64     `json:"id"`
	Body             string    `json:"body"`
	User             User      `json:"user"`
	Resolver         *User     `json:"resolver"`
	Path             string    `json:"path"`
	CommitID         string    `json:"commit_id"`
	DiffHunk         string    `json:"diff_hunk"`
	Position         int64     `json:"position"`
	OriginalPosition int64     `json:"original_position"`
	CreatedAt        time.Time `json:"created_at"`
	HTMLURL          string    `json:"html_url"`
}

type NewReview struct {
	CommitID string
	Body     string
	Comments []LineComment
}

type LineComment struct {
	Path       string `json:"path"`
	Line       int64  `json:"new_position"`
	ExtraLines int64  `json:"extra_lines_count,omitempty"`
	Body       string `json:"body"`
}

type Commit struct {
	SHA     string        `json:"sha"`
	Commit  CommitDetails `json:"commit"`
	Author  *User         `json:"author"`
	Parents []Parent      `json:"parents"`
}

type Parent struct {
	SHA string `json:"sha"`
}

type CommitDetails struct {
	Message string       `json:"message"`
	Author  CommitPerson `json:"author"`
}

type CommitPerson struct {
	Name string `json:"name"`
}

type Reaction struct {
	Content string `json:"content"`
	User    User   `json:"user"`
}

type IssueCommentPayload struct {
	Action     string     `json:"action"`
	Issue      Issue      `json:"issue"`
	Comment    Comment    `json:"comment"`
	Repository Repository `json:"repository"`
	Sender     User       `json:"sender"`
	IsPull     bool       `json:"is_pull"`
}
