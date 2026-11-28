export const maxGuildBatch = 64;
export const maxGuildAccountInput = 4352;
export const maxGuildBanSeconds = 31536000;

export function guildAccountIDs(value) {
  const ids = [...new Set(String(value ?? '').trim().split(/[\s,，]+/).filter(Boolean))];
  if (!ids.length || ids.length > maxGuildBatch || ids.some((id) => !/^[A-Za-z0-9_.-]{1,64}$/.test(id))) {
    throw new Error('请填写 1 至 64 个有效账号 ID，每行一个，也可用逗号分隔。');
  }
  return ids;
}

export function guildReason(value) {
  const reason = String(value ?? '').trim();
  if (!reason || [...reason].length > 160) throw new Error('操作原因需要 1 至 160 个字符。');
  return reason;
}
