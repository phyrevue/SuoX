export function createLatestRequests() {
  const requests = new Map<string, symbol>();

  return {
    start(key: string) {
      const token = Symbol(key);
      requests.set(key, token);
      return () => requests.get(key) === token;
    },
    invalidate(key: string) {
      requests.delete(key);
    },
  };
}
