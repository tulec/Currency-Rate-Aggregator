# Профилирование: найденное узкое место

12 декабря 2026, Go 1.26.1 windows/386, Intel Core i5-12400F.
Нагрузка `BenchmarkRefreshRates`: стандартный `RunParallel` с 12 логическими
CPU, два исправных mock-источника и один недоступный.
Кеш обходится; HTTP, Kafka и PostgreSQL в этом benchmark не участвуют.

Команда для полного воспроизводимого архива:

```powershell
./scripts/Export-Grade5Profiles.ps1
```

Профилируемый прогон дал 5951 ns/op, 780 B/op, 13 allocs/op.
Кеш отдельно: 233.3 ns/op, 64 B/op, 1 alloc/op. Это результаты конкретного
прогона, не гарантии производительности реальных банковских запросов.

## Конкретный участок кода

Memory-профиль с `alloc_space` показывает **все выделения за прогон**, а не
объём удерживаемой памяти. Всего в sampled профиле 758.11MB; 627.09MB
(82.72% flat) выделены непосредственно в
`internal/service/aggregator.go`, `Aggregator.fetchFreshRates`.

Команда `go tool pprof -alloc_space -list 'Aggregator.*fetchFreshRates'`
с соответствующим бинарником локализовала выделения:

| Строка | Операция | Sampled alloc_space |
| --- | --- | ---: |
| 191 | `make(chan fetchResult, len(a.clients))` | 266.05MB |
| 192 | `errgroup.Group`, уходит в heap через горутины | 49.50MB |
| 195 | замыкания `workers.Go(...)` | 135.01MB flat |
| 216 | `make([]domain.CurrencyRate, 0, len(a.clients))` | 176.53MB |

Таким образом, в нагрузке с мгновенными mock-источниками основной расход
аллокаций приходится на создание канала, среза и горутин на **каждый refresh**.
Сам канал результатов — около 35% всего sampled alloc_space. Это конкретный
кандидат для уменьшения выделений при дальнейшем переходе к постоянному
worker pool или изменению способа сбора результатов; выигрыш такой замены
в этой работе не измерялся и не заявляется.

В CPU-профиле крупнейший узел — `runtime.semasleep` (44.66% samples),
присутствуют `runtime.selectgo`, wakeup и блокировки. Это согласуется с
большим числом синхронизаций на очень быстрые mock-вызовы. Однако вывод об
узком месте опирается прежде всего на привязанные к исходнику аллокации:
один CPU top не доказывает, что реальный сервис ограничен scheduler.

В архив входят `refresh-rates.memory-source.txt`, оба raw `.pprof`, CPU/memory
top, логи benchmark и **точно соответствующий** `service-profile.test.exe`.
Числа в pprof являются sampled оценками; их не следует суммировать с
кумулятивными значениями вызываемых функций как независимые расходы.

## Открытие после распаковки

Из каталога `profiling` в архиве материалов:

```powershell
go tool pprof -top ./bin/service-profile.test.exe ./profiles/refresh-rates.cpu.pprof
go tool pprof -top -alloc_space ./bin/service-profile.test.exe ./profiles/refresh-rates.memory.pprof
go tool pprof -alloc_space -list 'Aggregator.*fetchFreshRates' ./bin/service-profile.test.exe ./profiles/refresh-rates.memory.pprof
```

Для отображения самих строк нужен доступ к соответствующему исходнику;
готовый listing сохранён в архиве, поэтому вывод можно проверить и без
совпадения абсолютного пути исходников на другой машине.
