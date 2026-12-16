package campaign

import (
	"context"
	"encoding/json"
	"strings"
)

// Explicit projections: only the applicant sees their PIN, never the
// inviter, operator or another participant. Never return a QQ digest.
func (s *Service) dashboard(ctx context.Context, query string, args ...any) (json.RawMessage, error) {
	var data []byte
	err := s.DB.QueryRowContext(ctx, query, args...).Scan(&data)
	return data, err
}

func (s *Service) User(ctx context.Context, uid int64) (json.RawMessage, error) {
	return s.dashboard(ctx, `SELECT jsonb_build_object('now',now(),
 'ranch',(SELECT public_access FROM ranch_shop WHERE id=1),
 'spend',ARRAY(SELECT jsonb_build_object('id',s.id,'name',s.name,'model',s.model,'tiers',s.tiers,
 'starts_at',s.starts_at,'ends_at',s.ends_at,'period_days',s.period_days,'spent',coalesce(p.spent,0),
 'resets_at',least(s.ends_at,(b.first_day+s.period_days)::timestamp AT TIME ZONE 'Asia/Shanghai'))
 FROM spend_campaigns s
 CROSS JOIN LATERAL (SELECT spend_period_start(s.starts_at,s.period_days,now()) AS first_day) b
 LEFT JOIN spend_progress p ON p.campaign_id=s.id AND p.user_id=$1 AND p.period_start=b.first_day
 WHERE s.enabled AND now()>=s.starts_at AND now()<s.ends_at ORDER BY s.id DESC),
 'events',ARRAY(SELECT jsonb_build_object('id',a.id,'rules',a.rules,'enabled',a.enabled,'open',`+openPeriod+`,
 'code',c.code,'qualified',(SELECT count(*) FROM campaign_members v WHERE v.code=c.code AND v.qualified),
 'invites',ARRAY(SELECT jsonb_build_object('id',v.id,'qualified',v.qualified,'bound_at',v.bound_at)
 FROM campaign_members v WHERE v.code=c.code ORDER BY v.id DESC LIMIT 50),
 'member',CASE WHEN m.id IS NULL THEN NULL ELSE jsonb_build_object('code',m.code,'paid',m.paid,'review',m.review,
 'qualified',m.qualified,'recharged',m.first_order_id IS NOT NULL,'reason',m.reason,'pin',m.pin,'qq_mask',m.qq_mask) END)
 FROM model_campaigns a LEFT JOIN campaign_codes c ON c.campaign_id=a.id AND c.owner_id=$1
 LEFT JOIN campaign_members m ON m.campaign_id=a.id AND m.user_id=$1
 WHERE a.enabled OR c.code IS NOT NULL OR m.id IS NOT NULL ORDER BY a.id DESC),
 'cards',ARRAY(SELECT (to_jsonb(t)-'issue_key'-'issuer_id'-'manual_spec'-'invite_member_id') ||
 jsonb_build_object('ranch',coalesce(t.manual_spec->>'source'='ranch',false)) FROM model_cards t WHERE user_id=$1 ORDER BY id DESC))`, uid)
}

type AdminQuery struct {
	ID     int64  `form:"id" binding:"min=0"`
	View   string `form:"view" binding:"omitempty,oneof=config review manual codes members"`
	Page   int    `form:"page" binding:"min=0,max=1000000"`
	Search string `form:"search" binding:"max=64"`
	Code   string `form:"code" binding:"max=24"`
}

// Each view reads one snapshot. Only expand member details, QQ checks and
// card aggregates for the current page, never for the entire campaign.
const adminHeader = `WITH chosen AS (
 SELECT id FROM model_campaigns WHERE $1::bigint=0 OR id=$1 ORDER BY id DESC LIMIT 1
)
SELECT jsonb_build_object(
 'page_size',25,
 'events',ARRAY(SELECT to_jsonb(a)||jsonb_build_object('locked',
 (SELECT m.id FROM campaign_members m WHERE m.campaign_id=a.id ORDER BY m.id DESC LIMIT 1) IS NOT NULL)
 FROM model_campaigns a ORDER BY id DESC),
 'pending',(SELECT count(*) FROM campaign_members WHERE campaign_id=(SELECT id FROM chosen) AND review='pending')
)`

const adminMembers = ` || (
 WITH filtered AS NOT MATERIALIZED (
   SELECT id,user_id,code,campaign_id,paid,review,reason,qq_mask,bound_at,reviewed_by,qualified,qq_hash,first_order_id IS NOT NULL AS recharged
   FROM campaign_members WHERE campaign_id=(SELECT id FROM chosen)
     AND ($3='' OR code=$3)
     AND CASE
       WHEN $4='' THEN NOT $2::boolean OR review='pending'
       WHEN $2 AND $4 ~ '^[0-9]+$' THEN user_id::text=$4
       ELSE strpos(user_id::text,$4)>0 OR strpos(code,$4)>0
     END
 ), page AS MATERIALIZED (SELECT * FROM filtered ORDER BY id DESC LIMIT $5 OFFSET $6)
 SELECT jsonb_build_object('total',(SELECT count(*) FROM filtered),
   'members',ARRAY(SELECT (to_jsonb(p)-'qq_hash') || jsonb_build_object(
     'owner_id',c.owner_id,
     'qualified_count',CASE WHEN $2 AND p.review='pending' THEN (SELECT count(*) FROM campaign_members v WHERE v.code=p.code AND v.qualified) END,
     'duplicate',$2 AND p.review='pending' AND EXISTS(SELECT 1 FROM campaign_members d WHERE d.campaign_id=p.campaign_id
       AND d.review='approved' AND d.qq_hash=p.qq_hash))
    FROM page p JOIN campaign_codes c ON c.code=p.code ORDER BY p.id DESC))
)`

const adminManualTotals = ` || (
 SELECT jsonb_build_object('manual_total',count(*),'manual_saved',coalesce(sum(used),0))
 FROM model_cards WHERE campaign_id=(SELECT id FROM chosen) AND code IS NULL
)`

const adminGrants = ` || (SELECT jsonb_build_object('manual_total',count(*),'manual_saved',coalesce(sum(used),0))
 FROM model_cards WHERE code IS NULL AND spend_id IS NULL AND manual_spec->>'source' IS DISTINCT FROM 'ranch') || jsonb_build_object('manual',ARRAY(
 SELECT to_jsonb(t)-'issue_key' FROM model_cards t WHERE code IS NULL AND spend_id IS NULL AND manual_spec->>'source' IS DISTINCT FROM 'ranch' ORDER BY id DESC LIMIT $2 OFFSET $3
))`

const adminCodes = ` || (
 WITH filtered AS NOT MATERIALIZED (
   SELECT code,owner_id FROM campaign_codes WHERE campaign_id=(SELECT id FROM chosen)
    AND ($2='' OR strpos(code,$2)>0 OR strpos(owner_id::text,$2)>0)
 ), page AS MATERIALIZED (SELECT * FROM filtered ORDER BY code LIMIT $3 OFFSET $4)
 SELECT jsonb_build_object('total',(SELECT count(*) FROM filtered),
 'codes',ARRAY(SELECT jsonb_build_object('code',c.code,'owner_id',c.owner_id,'bound',v.bound,'qualified',v.qualified,
 'paid',coalesce(v.paid,0),'issued',t.issued,'activated',t.activated,'saved',coalesce(t.saved,0))
 FROM page c CROSS JOIN LATERAL (
   SELECT count(*) bound,count(*) FILTER(WHERE qualified) qualified,sum(paid) FILTER(WHERE qualified) paid
   FROM campaign_members WHERE code=c.code
 ) v CROSS JOIN LATERAL (
   SELECT count(*) FILTER(WHERE NOT revoked) issued,count(activated_at) activated,sum(used) saved
   FROM model_cards WHERE code=c.code
 ) t ORDER BY c.code))
)`

func (s *Service) Admin(ctx context.Context, q AdminQuery) (json.RawMessage, error) {
	const limit = 25
	offset := (max(q.Page, 1) - 1) * limit
	search := strings.ToUpper(strings.TrimSpace(q.Search))
	switch q.View {
	case "codes":
		return s.dashboard(ctx, adminHeader+adminManualTotals+adminCodes, q.ID, search, limit, offset)
	case "manual":
		return s.dashboard(ctx, adminHeader+adminGrants, q.ID, limit, offset)
	case "review", "members":
		return s.dashboard(ctx, adminHeader+adminMembers, q.ID, q.View == "review", strings.ToUpper(strings.TrimSpace(q.Code)), search, limit, offset)
	default:
		return s.dashboard(ctx, adminHeader, q.ID)
	}
}
