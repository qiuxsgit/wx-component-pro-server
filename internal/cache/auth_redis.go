package cache

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/redis/go-redis/v9"
)

var getDelScript = redis.NewScript(`
local value = redis.call("GET", KEYS[1])
if value then
	redis.call("DEL", KEYS[1])
end
return value
`)

func (r *Redis) GetDel(ctx context.Context, key string) (string, bool, error) {
	value, err := getDelScript.Run(ctx, r.c, []string{key}).Text()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("cache.Redis.GetDel: %w", err)
	}
	return value, true, nil
}

var compareAndSwapScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) ~= ARGV[1] then
	return 0
end
if ARGV[2] == "" then
	redis.call("DEL", KEYS[1])
else
	local remaining = redis.call("PTTL", KEYS[1])
	if remaining < 0 then
		redis.call("SET", KEYS[1], ARGV[2])
	else
		redis.call("SET", KEYS[1], ARGV[2], "PX", math.max(1, remaining))
	end
end
return 1
`)

func (r *Redis) CompareAndSwap(ctx context.Context, key, old, next string) (bool, error) {
	n, err := compareAndSwapScript.Run(ctx, r.c, []string{key}, old, next).Int()
	if err != nil {
		return false, fmt.Errorf("cache.Redis.CompareAndSwap: %w", err)
	}
	return n == 1, nil
}

var refreshIfEqualScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) ~= ARGV[1] then return 0 end
if ARGV[2] == "0" then redis.call("PERSIST", KEYS[1]) else redis.call("PEXPIRE", KEYS[1], ARGV[2]) end
return 1
`)

func (r *Redis) RefreshIfEqual(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	n, err := refreshIfEqualScript.Run(ctx, r.c, []string{key}, value, ttlMilliseconds(ttl)).Int64()
	if err != nil {
		return false, fmt.Errorf("cache.Redis.RefreshIfEqual: %w", err)
	}
	return n == 1, nil
}

var incrWithTTLScript = redis.NewScript(`
redis.call("INCR", KEYS[1])
if ARGV[1] == "0" then
	redis.call("PERSIST", KEYS[1])
else
	redis.call("PEXPIRE", KEYS[1], ARGV[1])
end
return redis.call("GET", KEYS[1])
`)

func (r *Redis) IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	n, err := incrWithTTLScript.Run(ctx, r.c, []string{key}, ttlMilliseconds(ttl)).Int64()
	if err != nil {
		return 0, fmt.Errorf("cache.Redis.IncrWithTTL: %w", err)
	}
	return n, nil
}

// Lua numbers cannot represent every int64. Compare Redis counters as signed decimal strings.
const quotaCounter = `
local function less(a, b)
	local a_negative = string.sub(a, 1, 1) == "-"
	local b_negative = string.sub(b, 1, 1) == "-"
	if a_negative ~= b_negative then
		return a_negative
	end
	if a_negative then
		a, b = string.sub(b, 2), string.sub(a, 2)
	end
	if #a ~= #b then
		return #a < #b
	end
	return a < b
end

local function read_counter(key)
	local count = redis.call("GET", key)
	if not count then
		return "0"
	end
	if count ~= "0" and (not string.match(count, "^%-?[1-9]%d*$") or
		less("9223372036854775807", count) or less(count, "-9223372036854775808")) then
		error("invalid integer counter")
	end
	return count
end
`

var takeQuotaScript = redis.NewScript(quotaCounter + `
for i, key in ipairs(KEYS) do
	local count = read_counter(key)
	if not less(count, ARGV[i * 2 - 1]) then
		return i - 1
	end
end
for i, key in ipairs(KEYS) do
	local exists = redis.call("EXISTS", key)
	redis.call("INCR", key)
	if exists == 0 and ARGV[i * 2] ~= "0" then
		redis.call("PEXPIRE", key, ARGV[i * 2])
	end
end
return -1
`)

func (r *Redis) TakeQuota(ctx context.Context, quotas []Quota) (int, error) {
	keys := make([]string, 0, len(quotas))
	args := make([]any, 0, 2*len(quotas))
	reserved := make(map[string]int64, len(quotas))
	for _, quota := range quotas {
		// Count earlier reservations for the same key without writing to Redis.
		prior := reserved[quota.Key]
		limit := max(quota.Limit, math.MinInt64+prior) - prior
		reserved[quota.Key]++
		keys = append(keys, quota.Key)
		args = append(args, limit, ttlMilliseconds(quota.TTL))
	}
	n, err := takeQuotaScript.Run(ctx, r.c, keys, args...).Int()
	if err != nil {
		return -1, fmt.Errorf("cache.Redis.TakeQuota: %w", err)
	}
	return n, nil
}

var returnQuotaScript = redis.NewScript(quotaCounter + `
for _, key in ipairs(KEYS) do
	read_counter(key)
end
for _, key in ipairs(KEYS) do
	local count = redis.call("GET", key)
	if count then
		if count == "1" or count == "0" or string.sub(count, 1, 1) == "-" then
			redis.call("DEL", key)
		else
			redis.call("DECR", key)
		end
	end
end
return 0
`)

func (r *Redis) ReturnQuota(ctx context.Context, keys []string) error {
	if err := returnQuotaScript.Run(ctx, r.c, keys).Err(); err != nil {
		return fmt.Errorf("cache.Redis.ReturnQuota: %w", err)
	}
	return nil
}

// An index must live as long as its longest-lived member.
const extendIndex = `
local function extend_index(key, ttl)
	if ttl == "0" then
		redis.call("PERSIST", key)
	else
		local remaining = redis.call("PTTL", key)
		if remaining >= 0 and remaining < tonumber(ttl) then
			redis.call("PEXPIRE", key, ttl)
		end
	end
end
`

var setIndexedScript = redis.NewScript(extendIndex + `
local exists = redis.call("EXISTS", KEYS[2])
redis.call("SADD", KEYS[2], KEYS[1])
if ARGV[2] == "0" then
	redis.call("SET", KEYS[1], ARGV[1])
else
	redis.call("SET", KEYS[1], ARGV[1], "PX", ARGV[2])
end
if exists == 0 and ARGV[2] ~= "0" then
	redis.call("PEXPIRE", KEYS[2], ARGV[2])
else
	extend_index(KEYS[2], ARGV[2])
end
return 0
`)

func (r *Redis) SetIndexed(ctx context.Context, key, index, value string, ttl time.Duration) error {
	if err := setIndexedScript.Run(ctx, r.c, []string{key, index}, value, ttlMilliseconds(ttl)).Err(); err != nil {
		return fmt.Errorf("cache.Redis.SetIndexed: %w", err)
	}
	return nil
}

var getIndexedScript = redis.NewScript(extendIndex + `
local value = redis.call("GET", KEYS[1])
if not value then
	return false
end
if ARGV[2] == "0" then
	redis.call("PERSIST", KEYS[1])
else
	redis.call("PEXPIRE", KEYS[1], ARGV[2])
end
extend_index(ARGV[1] .. value, ARGV[2])
return value
`)

func (r *Redis) GetIndexed(ctx context.Context, key, indexPrefix string, ttl time.Duration) (string, bool, error) {
	value, err := getIndexedScript.Run(ctx, r.c, []string{key}, indexPrefix, ttlMilliseconds(ttl)).Text()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("cache.Redis.GetIndexed: %w", err)
	}
	return value, true, nil
}

var delIndexedScript = redis.NewScript(`
local value = redis.call("GET", KEYS[1])
if value then
	redis.call("SREM", ARGV[1] .. value, KEYS[1])
	redis.call("DEL", KEYS[1])
end
return 0
`)

func (r *Redis) DelIndexed(ctx context.Context, key, indexPrefix string) error {
	if err := delIndexedScript.Run(ctx, r.c, []string{key}, indexPrefix).Err(); err != nil {
		return fmt.Errorf("cache.Redis.DelIndexed: %w", err)
	}
	return nil
}

var delIndexScript = redis.NewScript(`
for _, key in ipairs(redis.call("SMEMBERS", KEYS[1])) do
	redis.call("DEL", key)
end
return redis.call("DEL", KEYS[1])
`)

func (r *Redis) DelIndex(ctx context.Context, index string) error {
	if err := delIndexScript.Run(ctx, r.c, []string{index}).Err(); err != nil {
		return fmt.Errorf("cache.Redis.DelIndex: %w", err)
	}
	return nil
}

func ttlMilliseconds(ttl time.Duration) int64 {
	if ttl <= 0 {
		return 0
	}
	return max(1, ttl.Milliseconds())
}
