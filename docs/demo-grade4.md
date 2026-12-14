# Демонстрация на «4»

Нужны Docker Desktop с Linux-контейнерами и PowerShell. Первый запуск
скачивает образы и Go-модули. После сборки приложение использует только
локальные mock-источники и не обращается к банкам.

Из корня репозитория:

```powershell
./scripts/Invoke-Grade4Demo.ps1
```

Сценарий полностью собирает Dockerfile, запускает API, Kafka, PostgreSQL
и **два отдельных процесса consumer** через Compose. После успешной сборки
для повторной демонстрации можно передать `-SkipBuild`.

## Что показать преподавателю

1. Открыть `http://localhost:8080/rates?currency=USD` и
   `http://localhost:8080/rates/history?currency=USD&limit=10`.
   Сценарий проверяет, что в историю попали именно источники свежего ответа,
   включая время получения курса, а не просто старые записи.
2. Открыть сохранённый `members.txt`: два consumer в группе `currency-history`
   делят три партиции. В `offsets-before.txt` и `offsets-after.txt` виден
   прогресс на всех партициях; оба процесса продвинули offset, итоговый lag равен 0.
3. Открыть `summary.json` и `replayed-event.json`. Сценарий доставляет одно
   событие **60 раз** с разными ключами партиционирования. В PostgreSQL должны
   появиться **одна запись истории и один маркер обработки**, что сценарий
   проверяет SQL-запросами. Разные партиции позволяют обрабатывать дубли
   конкурентно в двух consumer.
4. Показать `internal/storage/events.go`: уникальный ID и история фиксируются
   одной транзакцией. В `internal/events/events.go` offset подтверждается после
   успешной транзакции. При сбое между этими действиями повтор безопасен.
5. Запустить `./scripts/Export-Grade4Profiles.ps1` и открыть ZIP с CPU/memory
   профилями, бенчмарками и соответствующим тестовым бинарником.

Каждый запуск сохраняет доказательства в отдельный каталог
`.tmp/grade4-demo/<run-id>/`. Сценарий завершается ошибкой, если проверка не
прошла. Он оставляет сервисы работающими и добавляет одну запись `Demo-*`
в историю; существующие данные не удаляются.

## Ручной запуск и остановка

```powershell
docker compose -f docker-compose.yml -f docker-compose.kafka.yml -f docker-compose.demo.yml up -d --build --scale consumer=2 postgres kafka kafka-init app consumer
docker compose -f docker-compose.yml -f docker-compose.kafka.yml -f docker-compose.demo.yml ps
docker compose -f docker-compose.yml -f docker-compose.kafka.yml -f docker-compose.demo.yml exec -T kafka /opt/kafka/bin/kafka-consumer-groups.sh --bootstrap-server kafka:19092 --describe --group currency-history --members --verbose
```

Проверка корректного завершения:

```powershell
docker compose -f docker-compose.yml -f docker-compose.kafka.yml -f docker-compose.demo.yml stop -t 15 app consumer
docker compose -f docker-compose.yml -f docker-compose.kafka.yml -f docker-compose.demo.yml logs --tail 20 app consumer
docker compose -f docker-compose.yml -f docker-compose.kafka.yml -f docker-compose.demo.yml ps -a
```

У приложения должны появиться `scheduler stopped` и `server stopped`, у
приложения и обоих consumer — код завершения 0. Повторный запуск без сборки:

```powershell
docker compose -f docker-compose.yml -f docker-compose.kafka.yml -f docker-compose.demo.yml up -d --scale consumer=2 app consumer
```

Чтобы остановить всё демонстрационное окружение с сохранением данных:

```powershell
docker compose -f docker-compose.yml -f docker-compose.kafka.yml -f docker-compose.demo.yml stop app consumer kafka postgres
```

Сопоставление всех требований с кодом: [grade4.md](grade4.md).
Профили для сдачи: [profile-bundle.md](profile-bundle.md).
Результат выполненной проверки: [verification-grade4.md](verification-grade4.md).
