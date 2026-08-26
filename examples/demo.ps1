$ErrorActionPreference = "Stop"
$Base = if ($env:BASE) { $env:BASE } else { "http://127.0.0.1:8080" }

Write-Host "== catalog =="
Invoke-RestMethod "$Base/v1/catalog" | ConvertTo-Json -Depth 6

Write-Host "== agent: generate spec from Redis Dockerfile =="
$dockerfile = [System.IO.File]::ReadAllText((Resolve-Path "examples/redis/Dockerfile"))
$agentBody = '{{"source":"dockerfile","content":{0}}}' -f ($dockerfile | ConvertTo-Json)
$generated = Invoke-RestMethod -Method POST "$Base/v1/agent/generate" -ContentType "application/json; charset=utf-8" -Body $agentBody
$generated | ConvertTo-Json -Depth 8

Write-Host "== provision redis tenant =="
$tenant = Invoke-RestMethod -Method POST "$Base/v1/tenants" -ContentType "application/json" -Body '{"name":"acme","service":"redis","replicas":1}'
$tenant | ConvertTo-Json -Depth 8
$id = $tenant.id

Write-Host "== scale to 2 =="
Invoke-RestMethod -Method POST "$Base/v1/tenants/$id/scale" -ContentType "application/json" -Body '{"replicas":2}' | ConvertTo-Json -Depth 6

Write-Host "== stop / start =="
Invoke-RestMethod -Method POST "$Base/v1/tenants/$id/stop" | Out-Null
Invoke-RestMethod -Method POST "$Base/v1/tenants/$id/start" | ConvertTo-Json -Depth 6

Write-Host "== delete =="
Invoke-RestMethod -Method DELETE "$Base/v1/tenants/$id" | ConvertTo-Json
