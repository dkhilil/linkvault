// One cell of the dashboard stats strip.
export default function DashboardItem({
  name,
  value,
  icon,
}: {
  name: string;
  value: number;
  icon: string;
}) {
  return (
    <div className="flex flex-col gap-2 bg-base-200 px-4 py-3.5">
      <div className="flex items-center justify-between gap-2">
        <p className="eyebrow truncate">{name}</p>
        <i className={`${icon} text-neutral text-base leading-none`}></i>
      </div>
      <p className="num text-3xl text-base-content">{value || 0}</p>
    </div>
  );
}
