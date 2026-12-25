import type { UpdateItem } from '$lib/api/updates';
import { statusTags } from '$lib/updates/updates';
import { Tag } from '../components/Tag';

export function StatusTags({ item }: { item: UpdateItem }) {
  return (
    <>
      {statusTags(item).map((tag) => (
        <span key={tag.text} title={tag.title}>
          <Tag tone={tag.tone} mono={false}>
            {tag.text}
          </Tag>
        </span>
      ))}
    </>
  );
}
