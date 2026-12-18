import Button from "antd/es/button";
import Form from "antd/es/form";
import Input from "antd/es/input";
import Modal from "antd/es/modal";
import message from "antd/es/message";
import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { api, errorText, type User } from "./api";
import { useHub } from "./context";

// ContactGate：首次登录强制引导——手机号和邮箱都没有时，必须至少填一个联系方式才能继续使用。
export function ContactGate() {
  const { user, setUser } = useHub();
  const navigate = useNavigate();
  const [form] = Form.useForm();
  const [busy, setBusy] = useState(false);
  if (user.phone || user.email) return null;

  const submit = async (v: { phone?: string; email?: string }) => {
    const phone = (v.phone || "").trim();
    const email = (v.email || "").trim();
    if (!phone && !email) {
      message.error("手机号和邮箱至少填写一个");
      return;
    }
    setBusy(true);
    try {
      const u = await api<User>("/me/profile", "PUT", { phone, email });
      setUser(u);
      message.success("联系方式已保存");
    } catch (e) {
      message.error(errorText(e));
    } finally {
      setBusy(false);
    }
  };
  const logout = async () => {
    try {
      await api("/auth/logout", "POST");
    } catch {
      /* 退出失败也回到登录页 */
    }
    setUser(null);
    navigate("/login");
  };
  return (
    <Modal
      open
      title="完善联系方式"
      closable={false}
      maskClosable={false}
      keyboard={false}
      footer={null}
    >
      <p>为了能收到工单提醒，请先填写至少一个联系方式（手机号或邮箱）。</p>
      <Form form={form} layout="vertical" onFinish={(v) => void submit(v)}>
        <Form.Item
          name="phone"
          label="手机号"
          rules={[{ pattern: /^\+?\d*$/, message: "只允许数字及前导加号" }]}
        >
          <Input placeholder="用于短信提醒" />
        </Form.Item>
        <Form.Item
          name="email"
          label="邮箱"
          rules={[{ type: "email", message: "请输入合法邮箱" }]}
        >
          <Input placeholder="用于邮件提醒" />
        </Form.Item>
        <Button type="primary" htmlType="submit" loading={busy}>
          保存并继续
        </Button>
        <Button type="link" onClick={() => void logout()} style={{ marginLeft: 8 }}>
          退出登录
        </Button>
      </Form>
    </Modal>
  );
}
