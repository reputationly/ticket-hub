import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import Button from "antd/es/button";
import Checkbox from "antd/es/checkbox";
import Input from "antd/es/input";
import Modal from "antd/es/modal";
import Select from "antd/es/select";
import Spin from "antd/es/spin";
import message from "antd/es/message";
import {
  CopyOutlined,
  DownloadOutlined,
  ReloadOutlined,
  SearchOutlined,
} from "@ant-design/icons";
import dayjs from "dayjs";
import { api, errorText } from "./api";
import { useHub } from "./context";

type IpItem = {
  label?: string;
  addr?: string;
  mask?: string;
  gw?: string;
  vlan?: string;
  src?: string;
  extra?: string;
  edited?: boolean;
};
type MacItem = {
  label?: string;
  raw?: string;
  norm?: string;
  edited?: boolean;
};
type ConnItem = {
  dir?: string;
  local?: string;
  peer?: string;
  peerPort?: string;
  cable?: string;
  module?: string;
  node?: string;
  odf?: string;
  src?: string;
};
type LinkItem = { local?: string; peer?: string; peerPort?: string; src?: string };
type Account = { user?: string; pass?: string; hint?: string; edited?: boolean };
type BakedLog = {
  ts?: string;
  by?: string;
  f?: string;
  prev?: string;
  next?: string;
  reason?: string;
};
type Device = {
  id: number;
  name: string;
  type: string;
  cabinet?: string;
  u?: string;
  slot?: string;
  rack?: string;
  sn?: string;
  macs?: MacItem[];
  ips?: IpItem[];
  links?: LinkItem[];
  conns?: ConnItem[];
  account?: Account;
  model?: string;
  vendor?: string;
  note?: string;
  pair?: string;
  pairType?: string;
  pairU?: string;
  log?: BakedLog[];
};
type Meta = {
  generated?: string;
  sources?: { name?: string; use?: string }[];
  stats?: {
    total?: number;
    withIp?: number;
    withMac?: number;
    withSn?: number;
    withConns?: number;
    types?: Record<string, number>;
  };
  racks?: Record<string, Record<string, string>>;
  rackDevices?: Record<string, Record<string, string>>;
};
type ChangeRow = {
  id: number;
  username: string;
  action: string;
  target: string;
  field?: string;
  before?: string;
  after?: string;
  reason?: string;
  created_at: string;
};
type LogRow = {
  ts: string;
  by: string;
  dev: string;
  f: string;
  prev: string;
  next: string;
  reason?: string;
};

type EditKind = "sn" | "ip" | "mac" | "account";
type EditDraft = {
  kind: EditKind;
  device: Device;
  label?: string;
  value: string;
  user?: string;
  pass?: string;
  reason: string;
};

const normAl = (v?: string) => (v || "").replace(/[^0-9a-z]/gi, "").toUpperCase();
const normHex = (v?: string) => (v || "").replace(/[^0-9a-f]/gi, "").toLowerCase();
const nonEmpty = (v?: string) => !!(v && v.trim());
const dash = (v?: string) => (nonEmpty(v) ? v : "—");

function scoreOf(d: Device, raw: string): number {
  const q = raw.trim();
  if (!q) return 0;
  const qAl = normAl(q);
  const qHex = normHex(q);
  const qLow = q.toLowerCase();
  let best = 0;
  if (nonEmpty(d.sn) && normAl(d.sn) === qAl) best = Math.max(best, 1000);
  if (nonEmpty(d.rack) && normAl(d.rack) === qAl) best = Math.max(best, 480);
  (d.macs || []).forEach((m) => {
    if ((m.norm || normHex(m.raw)) === qHex) best = Math.max(best, 960);
  });
  if (qHex.length >= 6) {
    (d.macs || []).forEach((m) => {
      const n = m.norm || normHex(m.raw);
      if (n.endsWith(qHex)) best = Math.max(best, 860);
      else if (n.includes(qHex)) best = Math.max(best, 720);
    });
  }
  (d.ips || []).forEach((i) => {
    const a = (i.addr || "").toLowerCase();
    if (a === qLow) best = Math.max(best, 920);
    else if (a.includes(qLow) && qLow.length >= 6) best = Math.max(best, 620);
  });
  if (nonEmpty(d.sn) && normAl(d.sn).includes(qAl) && qAl.length >= 6)
    best = Math.max(best, 700);
  if (normAl(d.name).includes(qAl) && qAl.length >= 3) best = Math.max(best, 540);
  if (d.type.includes(q)) best = Math.max(best, 300);
  if (nonEmpty(d.cabinet) && normAl(d.cabinet) === qAl) best = Math.max(best, 260);
  if (nonEmpty(d.cabinet) && qAl.length >= 2 && normAl(d.cabinet).includes(qAl))
    best = Math.max(best, 180);
  return best;
}

function primaryIP(d: Device) {
  const ip = (d.ips || []).find((i) => /业务面/.test(i.label || "")) || (d.ips || [])[0];
  return ip?.addr || "";
}

function fmtTs(s: string) {
  const t = dayjs(s);
  return t.isValid() ? t.format("YYYY-MM-DD HH:mm:ss") : s;
}

function CopyBtn({ value, label }: { value?: string; label?: string }) {
  if (!value) return null;
  return (
    <button
      type="button"
      className="dv-copy"
      title={`复制${label || ""}`}
      onClick={(e) => {
        e.stopPropagation();
        const p = navigator.clipboard?.writeText(value);
        if (p) p.then(() => message.success("已复制")).catch(() => message.error("复制失败"));
        else message.error("复制失败");
      }}
    >
      <CopyOutlined />
    </button>
  );
}

function RackView({
  d,
  devices,
  meta,
  onShowByName,
}: {
  d: Device;
  devices: Device[];
  meta: Meta;
  onShowByName: (name: string) => void;
}) {
  const bodyRef = useRef<HTMLDivElement | null>(null);
  // 对齐原工具 centerRacks()：高亮 U 位滚动到机柜视图中部
  useEffect(() => {
    const body = bodyRef.current;
    if (!body) return;
    const hi = body.querySelector<HTMLElement>(".dv-unit.hi");
    if (!hi) return;
    const hb = hi.getBoundingClientRect();
    const bb = body.getBoundingClientRect();
    const delta = hb.top - bb.top - body.clientHeight / 2 + hb.height / 2;
    body.scrollTop = Math.max(0, body.scrollTop + delta);
  }, [d.id, d.cabinet, d.u]);
  if (/^SFU/.test(d.type)) {
    const slotOf = (x: Device) => {
      const m = /SLOT(\d+)/i.exec(x.u || "");
      return m ? parseInt(m[1], 10) : 999;
    };
    const sibs = devices
      .filter((x) => x.cabinet === d.cabinet && /^SFU/.test(x.type))
      .sort((a, b) => slotOf(a) - slotOf(b) || a.name.localeCompare(b.name));
    return (
      <div className="dv-sfu">
        <div className="dv-rt">{d.cabinet || ""} 柜 SFU 交换板排列（从左到右）</div>
        <div className="dv-sfu-row">
          {sibs.map((x) => {
            const m = /SLOT(\d+)/i.exec(x.u || "");
            const idx = (x.name.match(/\.UBS0-1-(\d+)$/) || [])[1];
            return (
              <button
                type="button"
                key={x.name}
                className={`dv-sfucard ${x.name === d.name ? "hi" : ""}`}
                title={x.name}
                onClick={() => onShowByName(x.name)}
              >
                <span className="slot">{m ? `SLOT${m[1]}` : dash(x.u)}</span>
                <span className="kind">SFU</span>
                <span className="idx">UBS0-1-{idx || "—"}</span>
              </button>
            );
          })}
        </div>
        <div className="dv-rk-note">
          本柜共 {sibs.length} 块 SFU 交换板（{sibs.map((x) => x.u || "").join(" / ")}），红色为当前查询设备；点击任意卡可跳转
        </div>
      </div>
    );
  }
  const m = /^(\d+)(?:\s*[-–]\s*(\d+))?$/.exec((d.u || "").trim());
  if (!m) return null;
  let a = parseInt(m[1], 10);
  let b = m[2] ? parseInt(m[2], 10) : a;
  if (b < a) [a, b] = [b, a];
  const cab = d.cabinet || "";
  const map = meta.racks?.[cab] || {};
  const devMap = meta.rackDevices?.[cab] || {};
  const rows = [];
  for (let u = 48; u >= 1; u--) {
    const hi = u >= a && u <= b;
    const lb = map[String(u)] || "";
    const dev = devMap[String(u)] || "";
    rows.push(
      <div
        key={u}
        className={`dv-unit ${hi ? "hi" : ""} ${lb ? "occ" : ""} ${dev ? "click" : ""}`}
        title={dev || undefined}
        onClick={dev ? () => onShowByName(dev) : undefined}
      >
        <span className="n">{u % 5 === 0 || hi || lb ? u : ""}</span>
        <span className="lb">{lb}</span>
        <span className="bar" />
      </div>,
    );
  }
  return (
    <div className="dv-rack">
      <div className="dv-rt">{dash(cab)} 立面 · 设备分布</div>
      <div className="dv-rack-body" ref={bodyRef}>{rows}</div>
      <div className="dv-rk-note">
        本机 U{a}
        {b > a ? `–${b}` : ""} · 点击任意 U 位可跳转该设备
      </div>
      <div className="dv-rk-legend">
        CPU·NPU·UBIO 刀片｜SFU 交换｜SMN 管理｜灵衢 互联｜RM310 机柜管理｜SW 交换机｜TRK 带外｜CCAE 通算
      </div>
    </div>
  );
}

function DeviceCard({
  d,
  devices,
  meta,
  logCount,
  onEdit,
  onOpenLog,
  onShowByName,
}: {
  d: Device;
  devices: Device[];
  meta: Meta;
  logCount: number;
  onEdit: (kind: EditKind, d: Device, label?: string) => void;
  onOpenLog: (name: string) => void;
  onShowByName: (name: string) => void;
}) {
  const [pw, setPw] = useState(false);
  const facts: [string, React.ReactNode][] = [
    ["设备类型", d.type],
    ["机柜", dash(d.cabinet)],
    ["U 位 / 槽位", dash(d.u)],
    [
      "机柜 SN",
      nonEmpty(d.rack) ? (
        <>
          <span className="dv-mono">{d.rack}</span>
          <CopyBtn value={d.rack} />
        </>
      ) : (
        "—"
      ),
    ],
    [
      "设备 SN",
      <>
        {nonEmpty(d.sn) ? (
          <>
            <span className="dv-mono">{d.sn}</span>
            <CopyBtn value={d.sn} />
          </>
        ) : (
          <span className="dv-muted">未录入</span>
        )}
        <button type="button" className="dv-editbtn" onClick={() => onEdit("sn", d)}>
          {nonEmpty(d.sn) ? "改" : "录入 SN"}
        </button>
        {logCount > 0 && (
          <button type="button" className="dv-logchip" title="查看修改日志" onClick={() => onOpenLog(d.name)}>
            日志 {logCount}
          </button>
        )}
      </>,
    ],
    ["厂商 / 型号", [d.vendor, d.model].filter(Boolean).join(" · ") || "—"],
  ];
  const ipList = (d.ips || []).filter((i) => String(i.label || "").indexOf("调测") < 0);
  const macs = d.macs || [];
  const cs = d.conns || [];
  const bySrc: Record<string, ConnItem[]> = {};
  cs.forEach((c) => {
    const k = (c.src || "").trim();
    (bySrc[k] = bySrc[k] || []).push(c);
  });
  const srcKeys = Object.keys(bySrc);
  const picked: ConnItem[] = [];
  for (let i = 0; picked.length < 12; i++) {
    let progressed = false;
    for (const k of srcKeys) {
      if (i < bySrc[k].length && picked.length < 12) {
        picked.push(bySrc[k][i]);
        progressed = true;
      }
    }
    if (!progressed) break;
  }
  const sources = Array.from(
    new Set(
      (d.ips || [])
        .map((i) => i.src)
        .concat((d.conns || []).map((c) => c.src))
        .concat((d.links || []).map((l) => l.src))
        .filter(Boolean) as string[],
    ),
  );
  const pd = d.pair ? devices.find((x) => x.name === d.pair) : undefined;
  const psn = pd && nonEmpty(pd.sn) ? pd.sn : "未录入";
  const pu = d.pairU || pd?.u || "-";
  return (
    <div className="dv-card">
      <div className="dv-card-top">
        <span className="dv-badge">{d.type}</span>
        <span className="dv-dname">{d.name}</span>
        <CopyBtn value={d.name} />
      </div>
      <div className="dv-card-body">
        <div className="dv-main">
          <div className="dv-sec-t">基本信息</div>
          <div className="dv-grid">
            {facts.map(([k, v]) => (
              <div className="dv-fact" key={k}>
                <div className="k">{k}</div>
                <div className="v">{v}</div>
              </div>
            ))}
          </div>
          {!nonEmpty(d.sn) && !macs.length && (
            <div className="dv-note">
              该设备<b>不在 SN/MAC 收集表内</b>（无设备 SN 与 MAC），日常定位请以上方机柜 / U 位与下方“上下行连线”为准。
            </div>
          )}
          {d.pair && (
            <>
              <div className="dv-sec-t">{d.pairType || "配对"} 对应关系</div>
              <div className="dv-pairbox">
                <div className="dv-pairrow">
                  <span className="k">对应 {d.pairType || ""}</span>
                  <span className="dv-mono">{d.pair}</span>
                  <button type="button" className="dv-logchip" onClick={() => onShowByName(d.pair || "")}>
                    跳到该设备
                  </button>
                </div>
                <div className="dv-pairrow">
                  <span className="k">U 位</span>
                  <span className="dv-mono">U{pu}</span>
                  <span className="k" style={{ marginLeft: 16 }}>
                    SN
                  </span>
                  <span className="dv-mono">{psn}</span>
                  {psn !== "未录入" && <CopyBtn value={psn} />}
                </div>
                <div className="dv-hint2">
                  配对规则：同柜按顺序一一对应 —— CPU 14/15/16/17/28/29/30/31 ↔ NPU 18/19/20/21/23/24/25/26。
                </div>
              </div>
            </>
          )}
          <div className="dv-sec-t">IP 规划（LLD）</div>
          {ipList.length ? (
            <div className="dv-tblwrap">
              <table className="dv-iptbl">
                <thead>
                  <tr>
                    <th>用途</th>
                    <th>IP 地址</th>
                    <th>掩码</th>
                    <th>网关</th>
                    <th>VLAN</th>
                    <th>来源</th>
                  </tr>
                </thead>
                <tbody>
                  {ipList.map((i) => (
                    <tr key={i.label || i.addr}>
                      <td>{i.label}</td>
                      <td className="dv-addr">
                        {i.addr}
                        <CopyBtn value={i.addr} />
                        <button type="button" className="dv-editbtn" onClick={() => onEdit("ip", d, i.label || "")}>
                          改
                        </button>
                      </td>
                      <td className="dv-dim">{dash(i.mask)}</td>
                      <td className="dv-dim">{dash(i.gw)}</td>
                      <td className="dv-dim">{dash(i.vlan)}</td>
                      <td className="dv-muted dv-small">
                        {i.src || ""}
                        {nonEmpty(i.extra) ? ` · ${i.extra}` : ""}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <div className="dv-note">
              该设备在 LLD 中<b>无规划 IP</b>
              {d.type.indexOf("SFU") >= 0
                ? "：SFU 交换板不带管理 IP，现场通过 1 号 MGHT 口（默认 192.168.240.100）或 3 号 IOIO 口串口登录"
                : "，请以现场实际或版本配套表为准"}
              。
            </div>
          )}
          {macs.length > 0 && (
            <>
              <div className="dv-sec-t">MAC 地址（收集表）</div>
              <div className="dv-macs">
                {macs.map((mm) => (
                  <div className="dv-macrow" key={mm.label || mm.raw}>
                    <span className="lb">{mm.label}</span>
                    <span className="mv">{mm.raw}</span>
                    <CopyBtn value={mm.raw} />
                    <button type="button" className="dv-editbtn" onClick={() => onEdit("mac", d, mm.label || "")}>
                      改
                    </button>
                  </div>
                ))}
              </div>
            </>
          )}
          <div className="dv-sec-t">上下行连线（LLD）</div>
          {cs.length ? (
            <>
              <div className="dv-tblwrap">
                <table className="dv-conntbl">
                  <thead>
                    <tr>
                      <th>方向</th>
                      <th>本端端口</th>
                      <th>对端设备</th>
                      <th>对端端口</th>
                      <th>线缆类型</th>
                      <th>模块</th>
                      <th>来源</th>
                    </tr>
                  </thead>
                  <tbody>
                    {picked.map((c, ix) => (
                      <tr key={`${c.local}-${c.peer}-${ix}`}>
                        <td>
                          <span className={`dv-tag ${c.dir === "上行侧" ? "up" : "down"}`}>{c.dir}</span>
                        </td>
                        <td className="dv-mono">{c.local || "—"}</td>
                        <td className="dv-peer" title={c.peer || ""}>
                          {c.peer || "—"}
                        </td>
                        <td className="dv-mono">{c.peerPort || "—"}</td>
                        <td>{dash(c.cable)}</td>
                        <td>{dash(c.module)}</td>
                        <td className="dv-muted dv-small">
                          {(c.src || "").trim()}
                          {nonEmpty(c.node) ? ` · 超节点 ${c.node}` : ""}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <div className="dv-more">
                该设备共 <b>{cs.length}</b> 条连线记录，此处按来源轮流列前 {picked.length} 条；来源：
                {srcKeys.map((k) => `${k}（${bySrc[k].length}）`).join("、")}。
              </div>
            </>
          ) : (
            <div className="dv-note">LLD 连线表未收录该设备的物理连线，请以落位图或现场实际为准。</div>
          )}
          <div className="dv-sec-t">账号密码</div>
          {d.account ? (
            <div className="dv-acc">
              <div className="dv-row">
                <span className="k">账号</span>
                <span className="v">{d.account.user}</span>
                <span className="k" style={{ marginLeft: 8 }}>
                  密码
                </span>
                <span className="v dv-mono">{pw ? d.account.pass : "••••••••"}</span>
                <button type="button" className="dv-pw" onClick={() => setPw(!pw)}>
                  {pw ? "隐藏" : "显示"}
                </button>
                <CopyBtn value={d.account.user} label="账号" />
                <CopyBtn value={d.account.pass} label="密码" />
                <button type="button" className="dv-editbtn" onClick={() => onEdit("account", d)}>
                  改
                </button>
                <span className="k" style={{ marginLeft: 8 }}>
                  来源
                </span>
                <span>{d.account.edited ? "现场修改" : "LLD 10.0 开局账户"}</span>
              </div>
              <div className="dv-hint">{d.account.hint}</div>
            </div>
          ) : (
            <div className="dv-acc">
              <div className="dv-row">
                <span className="k">账号</span>
                <span className="v dv-muted">未收录</span>
                <button type="button" className="dv-editbtn" onClick={() => onEdit("account", d)}>
                  录入账号密码
                </button>
              </div>
              <div className="dv-hint">该设备不在 LLD 10.0 开局账户清单内，可按现场实际录入。</div>
            </div>
          )}
          {sources.length > 0 && (
            <div className="dv-src">
              {sources.map((s) => (
                <span key={s}>来源：{s}</span>
              ))}
            </div>
          )}
        </div>
        <div className="dv-side">
          <RackView d={d} devices={devices} meta={meta} onShowByName={onShowByName} />
        </div>
      </div>
    </div>
  );
}

export function Devices() {
  const { user } = useHub();
  const [devices, setDevices] = useState<Device[]>([]);
  const [meta, setMeta] = useState<Meta>({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [q, setQ] = useState("");
  const [changes, setChanges] = useState<ChangeRow[]>([]);
  const [changeTotal, setChangeTotal] = useState(0);
  const [ftype, setFtype] = useState("");
  const [ftext, setFtext] = useState("");
  const [fip, setFip] = useState(false);
  const [browseOpen, setBrowseOpen] = useState(false);
  const [edit, setEdit] = useState<EditDraft | null>(null);
  const [saving, setSaving] = useState(false);
  const [logView, setLogView] = useState<{ device?: string } | null>(null);
  const resultsRef = useRef<HTMLDivElement | null>(null);

  const loadChanges = useCallback(async () => {
    const r = await api<{ items: ChangeRow[]; total: number }>("/devices/changes");
    setChanges(r.items);
    setChangeTotal(r.total);
  }, []);

  const load = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const r = await api<{ devices: Device[]; meta: Meta }>("/devices");
      setDevices(r.devices || []);
      setMeta(r.meta || {});
      await loadChanges();
    } catch (e) {
      setError(errorText(e));
    } finally {
      setLoading(false);
    }
  }, [loadChanges]);

  useEffect(() => {
    void load();
  }, [load]);

  const stats = meta.stats || {};
  const types = useMemo(
    () =>
      Object.keys(stats.types || {}).sort(
        (a, b) => (stats.types?.[b] || 0) - (stats.types?.[a] || 0),
      ),
    [stats.types],
  );

  const scored = useMemo(() => {
    const raw = q.trim();
    if (!raw) return [];
    return devices
      .map((d) => ({ d, s: scoreOf(d, raw) }))
      .filter((x) => x.s > 0)
      .sort((a, b) => b.s - a.s || a.d.name.localeCompare(b.d.name));
  }, [devices, q]);

  const browseRows = useMemo(() => {
    const txt = ftext.trim().toLowerCase();
    return devices.filter((d) => {
      if (ftype && d.type !== ftype) return false;
      if (fip && !(d.ips || []).length) return false;
      if (!txt) return true;
      const hay = [d.name, d.type, d.cabinet, d.u, d.sn, d.rack, primaryIP(d)]
        .concat((d.macs || []).map((m) => m.raw || ""))
        .join(" ")
        .toLowerCase();
      return hay.indexOf(txt) >= 0;
    });
  }, [devices, ftype, ftext, fip]);

  const auditLogRows: LogRow[] = useMemo(
    () =>
      changes.map((c) => ({
        ts: fmtTs(c.created_at),
        by: c.username,
        dev: c.target,
        f: c.field || "",
        prev: c.before || "",
        next: c.after || "",
        reason: c.reason || "",
      })),
    [changes],
  );

  const logsFor = useCallback(
    (name: string): LogRow[] => {
      const d = devices.find((x) => x.name === name);
      const baked = (d?.log || []).map((l) => ({
        ts: l.ts || "",
        by: l.by || "",
        dev: name,
        f: l.f || "",
        prev: l.prev || "",
        next: l.next || "",
        reason: l.reason || "",
      }));
      const audit = auditLogRows.filter((x) => x.dev === name);
      return [...audit, ...baked].sort((a, b) => (a.ts < b.ts ? 1 : -1));
    },
    [devices, auditLogRows],
  );

  const logCountFor = useCallback(
    (d: Device) => {
      const audit = changes.filter((c) => c.target === d.name).length;
      return audit + (d.log || []).length;
    },
    [changes],
  );

  const showDevice = (d: Device) => {
    setQ(d.sn || d.name);
    requestAnimationFrame(() =>
      resultsRef.current?.scrollIntoView({ behavior: "smooth", block: "start" }),
    );
  };
  const showByName = (name: string) => {
    const d = devices.find((x) => x.name === name);
    if (d) showDevice(d);
  };

  const openEdit = (kind: EditKind, d: Device, label?: string) => {
    if (kind === "account") {
      setEdit({
        kind,
        device: d,
        value: "",
        user: d.account?.user || "",
        pass: d.account?.pass || "",
        reason: "",
      });
      return;
    }
    let value = "";
    if (kind === "sn") value = d.sn || "";
    if (kind === "ip") value = (d.ips || []).find((i) => i.label === label)?.addr || "";
    if (kind === "mac") value = (d.macs || []).find((m) => m.label === label)?.raw || "";
    setEdit({ kind, device: d, label, value, reason: "" });
  };

  const saveEdit = async () => {
    if (!edit) return;
    if (!edit.reason.trim()) {
      message.warning("请填写修改原因");
      return;
    }
    const body: Record<string, string> = { op: edit.kind, reason: edit.reason };
    if (edit.kind === "account") {
      body.user = edit.user || "";
      body.pass = edit.pass || "";
    } else {
      body.value = edit.value;
      if (edit.label) body.label = edit.label;
    }
    setSaving(true);
    try {
      const r = await api<{ device: Device; change: ChangeRow }>(
        `/devices/${edit.device.id}`,
        "PUT",
        body,
      );
      setDevices((prev) => prev.map((x) => (x.id === r.device.id ? r.device : x)));
      await loadChanges();
      setEdit(null);
      message.success("已保存");
    } catch (e) {
      message.error(errorText(e));
    } finally {
      setSaving(false);
    }
  };

  const exportCSV = () => {
    const head = ["时间", "修改人", "设备名", "设备类型", "机柜", "U位/槽位", "字段", "原值", "新值", "修改原因"];
    const rows = auditLogRows.map((x) => {
      const d = devices.find((v) => v.name === x.dev);
      return [x.ts, x.by, x.dev, d?.type || "", d?.cabinet || "", d?.u || "", x.f, x.prev, x.next, x.reason || ""];
    });
    const csv =
      "\ufeff" +
      [head, ...rows]
        .map((r) => r.map((x) => `"${String(x ?? "").replace(/"/g, '""')}"`).join(","))
        .join("\r\n");
    const blob = new Blob([csv], { type: "text/csv;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `设备变更_${dayjs().format("YYYYMMDD_HHmm")}.csv`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 4000);
  };

  if (loading) {
    return (
      <div className="dv-loading">
        <Spin /> <span>正在载入设备台账…</span>
      </div>
    );
  }
  if (error) {
    return (
      <div className="dv-loading">
        <span>{error}</span>
        <Button icon={<ReloadOutlined />} onClick={() => void load()}>
          重试
        </Button>
      </div>
    );
  }
  if (!devices.length) {
    return <div className="dv-loading">暂无设备数据（请先在后台导入设备定位工具的初始台账）。</div>;
  }

  const raw = q.trim();
  const top = scored.slice(0, 24);
  const rel = raw
    ? scored.length
      ? scored.length === 1 && scored[0].s >= 860
        ? "精确匹配 1 台"
        : `匹配 ${scored.length} 台${scored.length > 1 ? "（按匹配度排序）" : ""}`
      : ""
    : "";
  const globalLogs = auditLogRows;
  const logRows = logView
    ? logView.device
      ? logsFor(logView.device)
      : globalLogs
    : [];
  const examples = (() => {
    const cpu = devices.find((d) => nonEmpty(d.sn) && d.type.indexOf("CPU") >= 0);
    const cpuMac = cpu?.macs?.length ? cpu.macs[0].raw : "";
    const firstIpDev = devices.find((d) => (d.ips || []).length);
    const ipEx = firstIpDev?.ips?.[0]?.addr || "";
    return [cpu?.sn || "", cpuMac || "", "AT950CPU-0xx", ipEx, "RM310-0xx"].filter(Boolean);
  })();
  const who = user.display_name || user.username;

  return (
    <div className="dv-page">
      <header className="dv-head">
        <div>
          <h1>KT 项目设备定位工具</h1>
          <div className="dv-sub">输入 SN / MAC / 设备名 / IP，快速定位设备与规划信息</div>
        </div>
        <div className="dv-stats">
          {[
            [stats.total || devices.length, "设备总数"],
            [stats.withIp || 0, "有规划 IP"],
            [stats.withSn || 0, "有 SN"],
            [stats.withMac || 0, "有 MAC"],
            [stats.withConns || 0, "有连线"],
            [types.length, "类型"],
          ].map(([n, l]) => (
            <div className="dv-stat" key={l}>
              <b>{n}</b>
              <span>{l}</span>
            </div>
          ))}
        </div>
      </header>

      <div className="dv-searchbox">
        <div className="dv-searchrow">
          <Input
            aria-label="设备搜索"
            value={q}
            allowClear
            placeholder="例如：设备 SN / MAC / 设备名 / IP"
            prefix={<SearchOutlined />}
            onChange={(e) => setQ(e.target.value)}
            onPressEnter={() =>
              resultsRef.current?.scrollIntoView({ behavior: "smooth", block: "start" })
            }
          />
          <Button
            type="primary"
            onClick={() =>
              resultsRef.current?.scrollIntoView({ behavior: "smooth", block: "start" })
            }
          >
            定位
          </Button>
          <Button onClick={() => setQ("")}>清空</Button>
        </div>
        <div className="dv-hints">
          <span className="lb">示例：</span>
          {examples.map((c) => (
            <button type="button" className="dv-chips" key={c} onClick={() => setQ(c)}>
              {c}
            </button>
          ))}
        </div>
        {changeTotal > 0 && (
          <div className="dv-toolbar">
            <span>
              修改记录：<b className="cnt">{changeTotal}</b> 条
            </span>
            <button type="button" className="dv-tbtn" onClick={() => setLogView({})}>
              变更日志
            </button>
            <button type="button" className="dv-tbtn" onClick={exportCSV}>
              <DownloadOutlined /> 导出变更 CSV
            </button>
          </div>
        )}
      </div>

      <div className="dv-rhead" ref={resultsRef}>
        <h2>查询结果</h2>
        <span className="dv-cnt">{raw ? rel : ""}</span>
      </div>

      {!raw && (
        <div className="dv-empty">
          <b>怎么用：</b>
          <ul>
            <li>
              粘贴 <b>设备 SN</b>（包装箱或设备标签上的长串）可唯一定位一台刀片；
            </li>
            <li>
              粘贴 <b>MAC</b>：支持 <code>aa:bb:cc:dd:ee:ff</code>、<code>aabb-ccdd-eeff</code>、纯 12 位十六进制，也支持只输后 6 位模糊查；
            </li>
            <li>
              输入 <b>设备名片段</b>（如 AT950CPU-0xx、UBS0-1-x、RM310-0xx）或 <b>IP 地址</b>也可反查；
            </li>
            <li>查询结果含：设备类型、机柜 / U 位、机柜 SN、设备 SN、全部 MAC、业务面 / 带外 IP、掩码网关 VLAN、上联端口、默认账号。</li>
          </ul>
        </div>
      )}
      {raw && !scored.length && (
        <div className="dv-empty">
          没有匹配 <b>{raw}</b> 的设备。
          <br />
          可尝试：设备 SN 全称、MAC 全称或后 6 位、设备名片段（如 AT950CPU-0xx）、IP 地址。
        </div>
      )}
      {top.map(({ d }) => (
        <DeviceCard
          key={d.id}
          d={d}
          devices={devices}
          meta={meta}
          logCount={logCountFor(d)}
          onEdit={openEdit}
          onOpenLog={(name) => setLogView({ device: name })}
          onShowByName={showByName}
        />
      ))}
      {scored.length > 24 && (
        <div className="dv-empty">仅显示前 24 条，请补充更精确的 SN 或 MAC。</div>
      )}

      <div className={`dv-browse ${browseOpen ? "open" : ""}`}>
        <button type="button" className="dv-browse-sum" onClick={() => setBrowseOpen(!browseOpen)}>
          <span className="arw">{browseOpen ? "▾" : "▸"}</span> 浏览全部设备（{browseRows.length} 台）· 可按类型与关键字筛选，点击行查看详情
        </button>
        {browseOpen && (
          <div className="dv-browse-inner">
            <div className="dv-filters">
              <Select
                value={ftype}
                style={{ minWidth: 240 }}
                onChange={(v) => setFtype(v)}
                options={[{ value: "", label: "全部设备类型" }].concat(
                  types.map((t) => ({ value: t, label: `${t}（${stats.types?.[t] || 0}）` })),
                )}
              />
              <Input
                placeholder="筛选：设备名 / 机柜 / MAC / IP"
                value={ftext}
                onChange={(e) => setFtext(e.target.value)}
                allowClear
                style={{ maxWidth: 320 }}
              />
              <Checkbox checked={fip} onChange={(e) => setFip(e.target.checked)}>
                只看有规划 IP
              </Checkbox>
            </div>
            <div className="dv-tblwrap">
              <table className="dv-list">
                <thead>
                  <tr>
                    <th>设备类型</th>
                    <th>设备名</th>
                    <th>机柜</th>
                    <th>U位/槽位</th>
                    <th>设备 SN</th>
                    <th>主要 IP</th>
                    <th>MAC 数</th>
                    <th>连线数</th>
                  </tr>
                </thead>
                <tbody>
                  {browseRows.slice(0, 400).map((d) => (
                    <tr key={d.id} onClick={() => showDevice(d)}>
                      <td>{d.type}</td>
                      <td className="nm">{d.name}</td>
                      <td>{dash(d.cabinet)}</td>
                      <td>{dash(d.u)}</td>
                      <td className="nm">{dash(d.sn)}</td>
                      <td className="ipc">{dash(primaryIP(d))}</td>
                      <td className="dv-muted">{(d.macs || []).length}</td>
                      <td className="dv-muted">{(d.conns || []).length}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {browseRows.length > 400 && (
              <div className="dv-more">仅显示前 400 条，请用筛选缩小范围。</div>
            )}
          </div>
        )}
      </div>

      <footer className="dv-foot">
        数据来源：
        {(meta.sources || []).map((s, i) => (
          <span key={i}>
            {i > 0 ? "；" : ""}
            <b>{s.name}</b>（{s.use}）
          </span>
        ))}
        <br />
        说明：IP / 掩码 / 网关 / VLAN 均取自 LLD 规划值，仅展示正式规划地址（调测地址已隐藏）；设备 SN 与 MAC 取自现场收集表，未在收集表内的网络设备以“上下行连线 + 线缆类型 + 模块 + 端口”替代显示。
        <br />
        设备 SN / MAC 已按《KT项目SN与MAC信息收集-20261209》刷新（404 台，含 NPU 128 台、1825 刀片 32 台），并按《KT液冷机柜条码扫码表——20261009》交叉核对。
        <br />
        支持现场就地修改 <b>SN / IP / MAC / 账号密码</b>：修改保存在服务器数据库，每次修改记录<b>修改人 / 时间 / 原因</b>，可通过「变更日志」查看、用「导出变更 CSV」留档。生成日期：{meta.generated || "—"}
      </footer>

      <Modal
        open={!!edit}
        title={
          edit
            ? edit.kind === "sn"
              ? `修改 SN · ${edit.device.name}`
              : edit.kind === "ip"
                ? `修改 IP · ${edit.label}`
                : edit.kind === "mac"
                  ? `修改 MAC · ${edit.label}`
                  : `修改账号密码 · ${edit.device.name}`
            : ""
        }
        onCancel={() => setEdit(null)}
        onOk={() => void saveEdit()}
        okText="保存修改"
        cancelText="取消"
        confirmLoading={saving}
        destroyOnClose
      >
        {edit && (
          <div className="dv-editor">
            {edit.kind === "sn" && (
              <label className="dv-field">
                <span>SN（留空 = 清除该设备 SN）</span>
                <Input
                  autoFocus
                  className="dv-mono"
                  placeholder="扫描或输入新 SN"
                  value={edit.value}
                  onChange={(e) => setEdit({ ...edit, value: e.target.value })}
                />
              </label>
            )}
            {edit.kind === "ip" && (
              <label className="dv-field">
                <span>IP 地址（留空 = 清除该条）</span>
                <Input
                  autoFocus
                  className="dv-mono"
                  value={edit.value}
                  onChange={(e) => setEdit({ ...edit, value: e.target.value })}
                />
                <small>
                  网关 {dash((edit.device.ips || []).find((i) => i.label === edit.label)?.gw)} 掩码{" "}
                  {dash((edit.device.ips || []).find((i) => i.label === edit.label)?.mask)}
                </small>
              </label>
            )}
            {edit.kind === "mac" && (
              <label className="dv-field">
                <span>MAC 地址（留空 = 清除该条）</span>
                <Input
                  autoFocus
                  className="dv-mono"
                  value={edit.value}
                  onChange={(e) => setEdit({ ...edit, value: e.target.value })}
                />
                <small>支持 aa:bb:cc:dd:ee:ff / aabb-ccdd-eeff / 12 位十六进制</small>
              </label>
            )}
            {edit.kind === "account" && (
              <>
                <label className="dv-field">
                  <span>账号（留空 = 清除账号密码）</span>
                  <Input
                    autoFocus
                    placeholder="如 Administrator"
                    value={edit.user || ""}
                    onChange={(e) => setEdit({ ...edit, user: e.target.value })}
                  />
                </label>
                <label className="dv-field">
                  <span>密码（留空 = 不改动原密码）</span>
                  <Input.Password
                    value={edit.pass || ""}
                    onChange={(e) => setEdit({ ...edit, pass: e.target.value })}
                  />
                </label>
              </>
            )}
            <div className="dv-edrow">
              <span className="k">修改人</span>
              <span className="v">{who}</span>
              <span className="dv-muted">（当前登录账号，自动记录）</span>
            </div>
            <label className="dv-field">
              <span>修改原因 *</span>
              <Input.TextArea
                rows={2}
                placeholder="如：资产核对 / 地址重规划 / 初次录入 / 改密"
                value={edit.reason}
                onChange={(e) => setEdit({ ...edit, reason: e.target.value })}
              />
            </label>
          </div>
        )}
      </Modal>

      <Modal
        open={!!logView}
        title={
          logView?.device
            ? `修改日志 · ${logView.device}`
            : `全部修改日志（${globalLogs.length}）`
        }
        onCancel={() => setLogView(null)}
        footer={null}
        width={1080}
      >
        <LogTable rows={logRows} />
      </Modal>
    </div>
  );
}

function LogTable({ rows }: { rows: LogRow[] }) {
  if (!rows.length) return <div className="dv-logempty">暂无修改记录。</div>;
  return (
    <div className="dv-tblwrap dv-logtblwrap">
      <table className="dv-logtbl">
        <thead>
          <tr>
            <th>时间</th>
            <th>修改人</th>
            <th>设备</th>
            <th>字段</th>
            <th>原值</th>
            <th>新值</th>
            <th>修改原因</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((x, i) => (
            <tr key={i}>
              <td>{x.ts}</td>
              <td>{x.by}</td>
              <td className="dv-mono">{x.dev || ""}</td>
              <td>{x.f}</td>
              <td className="dv-mono old">{x.prev || "（空）"}</td>
              <td className="dv-mono new">{x.next || "（清除）"}</td>
              <td>{x.reason || "—"}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
