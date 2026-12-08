import { avatarColor, initials } from "./model";

export default function Avatar(props: { id: string; name: string; size?: number }) {
  const size = props.size ?? 28;
  return (
    <span
      className="avatar"
      title={props.name}
      style={{ background: avatarColor(props.id), width: size, height: size, fontSize: size * 0.4 }}
    >
      {initials(props.name)}
    </span>
  );
}
