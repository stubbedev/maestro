<?php

namespace App\Providers;

use Illuminate\Support\Facades\Event;
use Illuminate\Support\ServiceProvider;
use League\Csv\Reader;

class AppServiceProvider extends ServiceProvider
{
    public function boot(): void
    {
        Event::listen('composer_package.league/csv:pre_uninstall', function (): void {
            file_put_contents(
                base_path('csv-uninstall.txt'),
                class_exists(Reader::class) ? "league/csv is still installed\n" : "league/csv is gone\n",
            );
        });
    }
}
