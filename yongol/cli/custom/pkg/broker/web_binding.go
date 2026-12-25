package broker

import (
	"context"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// 배포판 허용은 운영자 설정에서만 한다. TRMan은 대상이나 사용자 권한을 추가할 수 없다.
type webProof struct {
	token      string
	generation int64
	until      time.Time
}

type webRelease struct {
	applied atomic.Pointer[webProof]
	Version string `json:"version"`
	Digest  string `json:"digest"`
	OpenAPI string `json:"openapi_sha256"`
	Policy  string `json:"policy_sha256"`
	Authz   string `json:"authz_sha256"`
}

var releaseHash = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

func (a webService) validBinding() bool {
	w := a.Web
	if w == nil {
		return true
	}
	if a.Group != "MAN" || len(a.Name) > 50 || strings.HasPrefix(a.Name, "kube-") || slices.Contains([]string{"front", "frontman", "roleman", "trman", "msgman", "postgres", "registry", "cert-manager", "default"}, a.Name) {
		return false
	}
	port, err := strconv.ParseUint(a.target.Port(), 10, 16)
	if err != nil || port == 0 || a.Origin != "http://"+a.Name+"."+a.Name+".svc:"+strconv.FormatUint(port, 10) {
		return false
	}
	return commandToken.MatchString(w.Version) && releaseHash.MatchString(w.Digest) && releaseHash.MatchString(w.OpenAPI) && releaseHash.MatchString(w.Policy) && releaseHash.MatchString(w.Authz)
}

// 경로를 열 때와 관측을 회신할 때 같은 유효성 조건을 쓴다.
const desiredRoute = `SELECT token::text,generation,route_ready, floor(extract(epoch from (expires_at-statement_timestamp()))*1000)::bigint,
 COALESCE(gate_ready AND role_ready AND generation>0
 AND version=$2 AND digest=$3 AND web=jsonb_build_object('port',$4::integer,'openapi_sha256',$5::text,'policy_sha256',$6::text)
 AND path='/'||name||'/' AND api_path='/api/'||name||'/'
 AND service=name||'.'||name||'.svc'
 AND expires_at>clock_timestamp() AND expires_at<=statement_timestamp()+interval '55 seconds',false)
 FROM trman.web_desired WHERE name=$1`

func (b *browser) binding(ctx context.Context, a webService, observe bool) string {
	w := a.Web
	if w == nil || b.observer == nil || b.roles == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var token string
	var generation, remaining int64
	start := time.Now()
	var active, valid bool
	port, _ := strconv.Atoi(a.target.Port())
	err := b.observer.QueryRow(ctx, desiredRoute, a.Name, w.Version, w.Digest, port, w.OpenAPI, w.Policy).Scan(&token, &generation, &active, &remaining, &valid)
	if err != nil {
		return ""
	}
	valid = valid && remaining > 0 && remaining <= 55000 && b.roles.pins[a.Name] == w.Authz && b.roles.matchOperation(a.Name, "GET", "/"+a.Name+"/", false) != ""
	if !observe {
		local := w.applied.Load()
		if valid && active && local != nil && local.token == token && local.generation == generation && time.Now().Before(local.until) {
			return token
		}
		return ""
	}
	if valid {
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", a.target.Host)
		valid = err == nil
		if c != nil {
			c.Close()
		}
	}
	// 관측 중에 교체된 세대에는 응답하지 않는다. 자신 이외의 관측자는 DB가 차단한다.
	res, err := b.observer.Exec(ctx, `INSERT INTO trman.web_receipts(name,token,confirmed)
 SELECT name,token,$4 FROM trman.web_desired WHERE name=$1 AND token=$2::uuid AND generation=$3
 AND expires_at>clock_timestamp() AND (NOT $4 OR (gate_ready AND role_ready))
 ON CONFLICT(name,observer) DO UPDATE SET token=excluded.token,confirmed=excluded.confirmed`, a.Name, token, generation, valid)
	if err != nil || res.RowsAffected() != 1 || !valid {
		w.applied.Store(nil)
		return ""
	}
	w.applied.Store(&webProof{token, generation, start.Add(time.Duration(remaining) * time.Millisecond)})
	return token
}

func (b *browser) startObserver(ctx context.Context) error {
	if _, err := os.Stat("/run/trman/pgpass"); os.IsNotExist(err) {
		return nil
	}
	config, err := pgxpool.ParseConfig("host=postgres.postgres.svc port=5432 dbname=tongmun user=trman_web_tongmun sslmode=verify-full sslrootcert=/run/trman/ca.crt passfile=/run/trman/pgpass")
	if err != nil || config.ConnConfig.Password == "" || b.roles == nil {
		return badServices
	}
	config.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return badServices
	}
	b.observer = pool
	b.roles.pins = map[string]string{}
	for _, a := range b.apps {
		if a.Web != nil {
			b.roles.pins[a.Name] = a.Web.Authz
		}
	}
	go func() {
		defer pool.Close()
		tick := time.NewTicker(20 * time.Second)
		defer tick.Stop()
		for {
			for _, a := range b.apps {
				if a.Web != nil {
					b.binding(ctx, a, true)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return nil
}
