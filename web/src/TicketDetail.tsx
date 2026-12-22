import { ArrowLeftOutlined } from "@ant-design/icons";
import Alert from "antd/es/alert";
import Card from "antd/es/card";
import Collapse from "antd/es/collapse";
import Descriptions from "antd/es/descriptions";
import Timeline from "antd/es/timeline";
import { useEffect, useState } from "react";
import dayjs from "dayjs";
import { Link, useParams } from "react-router-dom";
import {
  api,
  dateText,
  errorText,
  events,
  type Ticket,
  type TicketEvent,
} from "./api";
import { Blank, Failure, PageHead, Status, useMobile } from "./common";
import { useHub } from "./context";

export function TicketDetail() {
  const { id } = useParams();
  const { catalog } = useHub();
  const mobile = useMobile();
  const [data, setData] = useState<{
    ticket: Ticket;
    events: TicketEvent[];
    upstream_link?: string;
  }>();
  const [error, setError] = useState("");
  const [reload, setReload] = useState(0);
  useEffect(() => {
    let active = true;
    setError("");
    api<{ ticket: Ticket; events: TicketEvent[]; upstream_link?: string }>(
      `/tickets/${id}`,
    )
      .then((v) => {
        if (active) setData(v);
      })
      .catch((e) => {
        if (active) setError(errorText(e));
      });
    return () => {
      active = false;
    };
  }, [id, reload]);
  if (!data)
    return (
      <>
        <Link to="/tickets">
          <ArrowLeftOutlined /> 返回工单列表
        </Link>
        <Failure error={error} retry={() => setReload((v) => v + 1)} />
        {!error && <Blank loading />}
      </>
    );
  const t = data.ticket;
  return (
    <>
      <Link className="back-link" to="/tickets">
        <ArrowLeftOutlined /> 返回工单列表
      </Link>
      <PageHead
        title={t.title}
        description={`${t.upstream_id} · ${catalog.kinds.find((k) => k.value === t.kind)?.label || t.kind}`}
        extra={<Status value={t.status} />}
      />
      <Failure error={error} />
      <div className="detail-grid">
        <Card title="工单信息">
          <Descriptions
            column={mobile ? 1 : 2}
            items={[
              ["工单编号", t.upstream_id],
              [
                "Bullbat系统链接",
                data.upstream_link ? (
                  <a
                    href={data.upstream_link}
                    target="_blank"
                    rel="noreferrer"
                    style={{ wordBreak: "break-all" }}
                  >
                    {data.upstream_link}
                  </a>
                ) : (
                  "—"
                ),
              ],
              [
                "工单类型",
                catalog.kinds.find((k) => k.value === t.kind)?.label || t.kind,
              ],
              ["当前状态", <Status value={t.status} />],
              ["优先级", t.priority],
              ["机房 / 园区", t.site],
              ["当前节点", t.node],
              ["处理人", t.assignee],
              ["截止时间", dateText(t.deadline)],
              ["上游创建时间", dateText(t.created_at_upstream)],
              ["上游更新时间", dateText(t.updated_at_upstream)],
              ["首次同步时间", dateText(t.created_at)],
              ["最近同步时间", dateText(t.updated_at)],
            ].map(([label, children], i) => ({
              key: i,
              label,
              children: children || "—",
            }))}
          />
          <Alert
            className="readonly-note"
            type="info"
            showIcon
            message="这里仅展示同步信息，认领和处理请前往上游系统。"
          />
        </Card>
        <Card
          title={
            <span>
              事件时间线{" "}
              <span className="count-pill">{data.events.length}</span>
            </span>
          }
        >
          <Timeline
            items={[...data.events].reverse().map((ev) => ({
              color: ev.type === "ticket.created" ? "green" : "blue",
              children: (
                <div>
                  <strong>
                    {events.find((e) => e.value === ev.type)?.label || ev.type}
                  </strong>
                  <p className="muted small">{dateText(ev.created_at)}</p>
                  <Collapse
                    size="small"
                    ghost
                    items={[
                      {
                        key: ev.id,
                        label: "查看变更快照",
                        children: (
                          <pre>
                            {JSON.stringify(
                              { before: ev.before, after: ev.after },
                              null,
                              2,
                            )}
                          </pre>
                        ),
                      },
                    ]}
                  />
                </div>
              ),
            }))}
          />
        </Card>
      </div>
      {t.kind === "tickethub" && (
        <UpstreamTicketFields t={t} mobile={mobile} />
      )}
      <Card className="raw-panel">
        <Collapse
          ghost
          items={[
            {
              key: "raw",
              label: "原始 JSON · 调试与字段核对",
              children: <pre>{JSON.stringify(t.raw, null, 2)}</pre>,
            },
          ]}
        />
      </Card>
    </>
  );
}


type FaultPoint = {
  type?: string;
  detail?: string;
  slot?: string;
  desc?: string;
  sn?: string | null;
  pn?: string | null;
  manufacturer?: string | null;
};
type RepairRecord = {
  detail?: string;
  operator?: string;
  create_time?: number;
};
type TicketLog = {
  operate_type?: string;
  detail?: string;
  operator?: string;
  create_time?: number;
};

function unixText(v: unknown) {
  const n = Number(v);
  return Number.isFinite(n) && n > 0
    ? dayjs.unix(n).format("YYYY-MM-DD HH:mm:ss")
    : "—";
}
const txt = (v: unknown) =>
  v === null || v === undefined || v === "" ? "—" : String(v);

// 上游工单字段（与邮件里的一致，除自定义邮箱字段外），特别是 Bullbat 系统链接。
function UpstreamTicketFields({ t, mobile }: { t: Ticket; mobile: boolean }) {
  const raw = (t.raw || {}) as Record<string, unknown>;
  const faults = Array.isArray(raw.fault_points)
    ? (raw.fault_points as FaultPoint[])
    : [];
  const repairs = Array.isArray(raw.repair_records)
    ? (raw.repair_records as RepairRecord[])
    : [];
  const logs = Array.isArray(raw.ticket_logs)
    ? (raw.ticket_logs as TicketLog[])
    : [];
  const fp = faults[0] || {};
  return (
    <Card title="上游工单详情（Bullbat）" className="upstream-ticket-panel">
      <Descriptions
        column={mobile ? 1 : 3}
        items={[
          ["工单来源", txt(raw.source)],
          ["报障责任人", txt(raw.creator)],
          ["当前操作人", txt(raw.operator)],
          ["报障时间", unixText(raw.create_time)],
          ["更新时间", unixText(raw.update_time)],
          ["产品", txt(raw.product)],
          ["设备型号", txt(raw.model)],
          ["故障设备", txt(raw.sn)],
          ["设备序列号", txt(raw.sn)],
          ["机房", txt(raw.idc)],
          ["机柜", txt(raw.rack)],
          ["U位", txt(raw.u_position)],
          ["IPv4", txt(raw.ipv4)],
          ["IPv6", txt(raw.ipv6)],
          [
            "故障现象",
            faults.length ? `${txt(fp.type)} - ${txt(fp.detail)}` : "—",
          ],
          ["故障槽位", txt(fp.slot)],
          ["故障现象描述", txt(fp.desc)],
          ["部件序列号", txt(fp.sn)],
          ["部件PN", txt(fp.pn)],
          ["部件厂商", txt(fp.manufacturer)],
        ].map(([label, children], i) => ({ key: i, label, children }))}
      />
      <div className="upstream-sub">故障点明细（共 {faults.length} 个）</div>
      {faults.length ? (
        <ol className="upstream-list">
          {faults.map((f, i) => (
            <li key={i}>
              <b>
                {txt(f.type)} - {txt(f.detail)}
              </b>
              {f.slot ? `（槽位 ${f.slot}）` : ""}
              {f.desc ? `：${f.desc}` : ""}
              {f.sn ? ` · 部件SN ${f.sn}` : ""}
              {f.pn ? ` · 部件PN ${f.pn}` : ""}
              {f.manufacturer ? ` · 部件厂商 ${f.manufacturer}` : ""}
            </li>
          ))}
        </ol>
      ) : (
        <div className="muted small">无</div>
      )}
      <div className="upstream-sub">维修记录</div>
      {repairs.length ? (
        <ul className="upstream-list">
          {repairs.map((r, i) => (
            <li key={i}>
              {unixText(r.create_time)} {txt(r.operator)}：{txt(r.detail)}
            </li>
          ))}
        </ul>
      ) : (
        <div className="muted small">无</div>
      )}
      <div className="upstream-sub">操作日志</div>
      {logs.length ? (
        <ul className="upstream-list">
          {logs.map((l, i) => (
            <li key={i}>
              {unixText(l.create_time)} {txt(l.operate_type)} {txt(l.operator)}：
              {txt(l.detail)}
            </li>
          ))}
        </ul>
      ) : (
        <div className="muted small">无</div>
      )}
    </Card>
  );
}
